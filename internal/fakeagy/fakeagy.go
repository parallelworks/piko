// Package fakeagy is a scripted Antigravity CLI that speaks the Agent Client Protocol, which piko's tests run in place of agy.
package fakeagy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parallelworks/piko/internal/antigravity"
)

const (
	// ScriptEnv names a JSON Script file.
	ScriptEnv = "PW_FAKE_AGY_SCRIPT"
	// LogEnv names a file the fake appends an Entry to, as JSON lines, for each request.
	LogEnv = "PW_FAKE_AGY_LOG"
	// SignedOutEnv signs the user's own login out, so its session requests, status and usage fail.
	SignedOutEnv = "PW_FAKE_AGY_SIGNED_OUT"
)

// Script says what the fake does with each prompt: the steps of the first rule whose When the prompt's last text block, the user's message, contains, else Default.
type Script struct {
	Rules   []Rule `json:"rules,omitempty"`
	Default []Step `json:"default,omitempty"`
	// QueueSteers makes a prompt sent during a turn wait for the turn to end and run as a turn of its own, as an agy that doesn't steer would.
	QueueSteers bool `json:"queueSteers,omitempty"`
	// AnswerAhead writes the answer to a prompt QueueSteers held ahead of the answer before it. Without it, either can come first.
	AnswerAhead bool `json:"answerAhead,omitempty"`
	// RefuseSteers fails a prompt sent during a turn, as an agy that runs one prompt at a time would.
	RefuseSteers bool `json:"refuseSteers,omitempty"`
	// Images reports taking images in a prompt, as agy does.
	Images bool `json:"images,omitempty"`
	// StartGate holds the fake as it starts until a file exists at this path.
	StartGate string `json:"startGate,omitempty"`
	// StartFail fails the fake's initialize with this message.
	StartFail string `json:"startFail,omitempty"`
	// Linger keeps the fake running once it stops reading, as it does at a message longer than the connection takes.
	Linger bool `json:"linger,omitempty"`
}

type Rule struct {
	When  string `json:"when"`
	Steps []Step `json:"steps"`
}

// Step is one thing the fake does in a turn.
type Step struct {
	Say   string `json:"say,omitempty"`
	Think string `json:"think,omitempty"`
	// Call calls piko's tool of that name over MCP, as agy calls an eager tool.
	Call string          `json:"call,omitempty"`
	Args json.RawMessage `json:"args,omitempty"`
	// Unannounced skips the tool_call update a call normally comes with.
	Unannounced bool `json:"unannounced,omitempty"`
	// Batch announces these calls together, as the calls of one reply, then makes them one after another once piko has all the announcements.
	Batch []Step `json:"batch,omitempty"`
	// Refuse, in a batch, reports the announced call failed with this text without making it, as agy answers a call it rejects.
	Refuse string `json:"refuse,omitempty"`
	// Own announces a tool of agy's own by this name, already completed with OwnResult, as one tool_call update and no other.
	Own       string `json:"own,omitempty"`
	OwnResult string `json:"ownResult,omitempty"`
	// Wait holds the turn until piko cancels it.
	Wait bool `json:"wait,omitempty"`
	// Gate holds the turn until a file exists at this path, or piko cancels it.
	Gate string `json:"gate,omitempty"`
	// Fail fails the prompt with this message.
	Fail string `json:"fail,omitempty"`
	// FailRequest fails the request to the model with this message, once its Gate opens, which agy passes on as the reply's text before it ends the turn as a finished one.
	FailRequest string `json:"failRequest,omitempty"`
	// Stop ends the turn with this stop reason.
	Stop acp.StopReason `json:"stop,omitempty"`
	// Late holds the step until piko cancels the turn and then does it all the same, as agy does before it takes the cancel in.
	Late bool `json:"late,omitempty"`
}

// Entry is one request the fake received.
type Entry struct {
	Method  string `json:"method"`
	Session string `json:"session,omitempty"`
	From    string `json:"from,omitempty"`
	Prompt  string `json:"prompt,omitempty"`
	Option  string `json:"option,omitempty"`
	Value   string `json:"value,omitempty"`
	// System is the agent's system prompt when a conversation starts.
	System string `json:"system,omitempty"`
	// Result is a tool's result text, for a call the fake made.
	Result string `json:"result,omitempty"`
	// Images counts the images a prompt or a tool's result held.
	Images int `json:"images,omitempty"`
	// ImageTypes is the MIME type of each image a prompt or a tool's result held.
	ImageTypes []string `json:"imageTypes,omitempty"`
	// Steer marks a prompt that arrived while its conversation's turn ran, which steers that turn.
	Steer bool `json:"steer,omitempty"`
	// Account is the email the fake was signed in with, for a request that starts or resumes a conversation.
	Account string `json:"account,omitempty"`
	// Home is the folder the fake was given for its rules, hooks and conversations, for the request that opens its connection.
	Home string `json:"home,omitempty"`
}

// ReadLog returns the entries the fake wrote to path.
func ReadLog(path string) ([]Entry, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var entry Entry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// Models are the models the fake offers, each with two thinking levels.
var Models = []string{"fake-pro", "fake-flash"}

// ContextUsed is how many tokens the fake reports the first request of a turn took of the context, and ContextGrowth how many more each request after it did. No turn's usage adds up to them, unlike agy's.
const (
	ContextUsed   = 4321
	ContextGrowth = 100
)

// Main runs `agy acp --gemini-dir <dir> --agent <name>` on stdio, or one of the account commands.
func Main(ctx context.Context) {
	if len(os.Args) > 1 {
		if run, ok := accountCommands[os.Args[1]]; ok {
			os.Exit(run(os.Args[2:]))
		}
	}
	flags := flag.NewFlagSet("agy", flag.ExitOnError)
	dir := flags.String("gemini-dir", "", "")
	_ = flags.String("agent", "", "")
	if len(os.Args) < 2 || os.Args[1] != "acp" {
		fmt.Fprintln(os.Stderr, "fake agy only runs acp and the account commands")
		os.Exit(2)
	}
	_ = flags.Parse(os.Args[2:])
	f := &fake{dir: *dir, env: environ(), sessions: map[string]*session{}}
	f.connect(os.Stdout, os.Stdin)
	select {
	case <-f.conn.Done():
		if script, _ := f.script(); script.Linger {
			f.log(Entry{Method: "linger"})
			select {
			case <-ctx.Done():
			case <-time.After(time.Minute):
			}
		}
	case <-ctx.Done():
	}
}

// connect serves f to the client that reads out and writes in. The connection starts to read before its constructor returns, and a prompt handled by then finds none, so nothing is read until f holds it.
func (f *fake) connect(out io.Writer, in io.Reader) {
	held := make(chan struct{})
	f.answers = &answers{out: out, more: sync.NewCond(&sync.Mutex{})}
	f.conn = acp.NewAgentSideConnection(f, f.answers, lateReader{in: in, start: held})
	close(held)
}

// lateReader reads nothing from in until start closes.
type lateReader struct {
	in    io.Reader
	start <-chan struct{}
}

func (r lateReader) Read(b []byte) (int, error) {
	<-r.start
	return r.in.Read(b)
}

// answers passes on what the fake writes, counting the prompts it answers.
type answers struct {
	out   io.Writer
	more  *sync.Cond
	count int
}

func (a *answers) Write(b []byte) (int, error) {
	n, err := a.out.Write(b)
	if strings.Contains(string(b), `"stopReason"`) {
		a.more.L.Lock()
		a.count++
		a.more.L.Unlock()
		a.more.Broadcast()
	}
	return n, err
}

func (a *answers) written() int {
	a.more.L.Lock()
	defer a.more.L.Unlock()
	return a.count
}

// wait returns once count prompts are answered.
func (a *answers) wait(count int) {
	a.more.L.Lock()
	defer a.more.L.Unlock()
	for a.count < count {
		a.more.Wait()
	}
}

type fake struct {
	dir string
	// env is the environment the fake started with.
	env      map[string]string
	conn     *acp.AgentSideConnection
	answers  *answers
	mu       sync.Mutex
	sessions map[string]*session
	next     atomic.Int64
	logMu    sync.Mutex
}

type session struct {
	model, effort string
	cancel        context.CancelFunc
	// turn is the turn the conversation runs, which a prompt arriving meanwhile steers.
	turn *turn
	// context is what the conversation's last request took, which its next turn opens by reporting again once an option is set, as agy's can.
	context int64
	set     bool
}

// turn is a turn the fake runs: the request it answers when it ends, the steer it hasn't taken up yet, and how many of its prompts it answered.
type turn struct {
	answer   chan outcome
	steer    *string
	answered int
	// queued are the prompts QueueSteers held while the turn ran, which run one after another once it ends.
	queued []queuedPrompt
}

type queuedPrompt struct {
	answer  chan outcome
	message string
}

type outcome struct {
	resp acp.PromptResponse
	err  error
	// requestFailed marks a turn that ended on a failed request, which has no usage.
	requestFailed bool
}

func (f *fake) log(entry Entry) {
	path := f.env[LogEnv]
	if path == "" {
		return
	}
	f.logMu.Lock()
	defer f.logMu.Unlock()
	data, _ := json.Marshal(entry)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.Write(append(data, '\n'))
}

func (f *fake) conversationPath(id string) string {
	return filepath.Join(f.dir, "antigravity-cli", "conversations", id+".db")
}

func (f *fake) system() string {
	data, _ := os.ReadFile(filepath.Join(f.dir, "config", "agents", "piko.md"))
	_, body, _ := strings.Cut(strings.TrimPrefix(string(data), "---\n"), "\n---\n")
	return strings.TrimSpace(body)
}

func (f *fake) start(id string) (acp.SessionId, error) {
	if _, ok := readLogin(f.dir); !ok {
		return "", acp.NewAuthRequired(nil)
	}
	if err := os.MkdirAll(filepath.Dir(f.conversationPath(id)), 0o700); err != nil {
		return "", err
	}
	s := &session{model: Models[0], effort: "high"}
	if data, err := os.ReadFile(f.conversationPath(id)); err == nil {
		_ = json.Unmarshal(data, &s.context)
	}
	f.mu.Lock()
	f.sessions[id] = s
	f.mu.Unlock()
	return acp.SessionId(id), nil
}

func (f *fake) newID() string {
	return "conv-" + strconv.FormatInt(int64(os.Getpid()), 10) + "-" + strconv.FormatInt(f.next.Add(1), 10)
}

func (f *fake) options(id string) []acp.SessionConfigOption {
	f.mu.Lock()
	s := f.sessions[id]
	f.mu.Unlock()
	models := acp.SessionConfigSelectOptionsUngrouped{}
	for _, model := range Models {
		models = append(models, acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(model), Name: "Fake " + model})
	}
	levels := acp.SessionConfigSelectOptionsUngrouped{{Value: "low", Name: "Low"}, {Value: "high", Name: "High"}}
	model, thought := acp.SessionConfigOptionCategoryModel, acp.SessionConfigOptionCategoryThoughtLevel
	return []acp.SessionConfigOption{
		{Select: &acp.SessionConfigOptionSelect{Id: "model", Name: "Model", Category: &model, CurrentValue: acp.SessionConfigValueId(s.model), Options: acp.SessionConfigSelectOptions{Ungrouped: &models}, Type: "select"}},
		{Select: &acp.SessionConfigOptionSelect{Id: "thought_level", Name: "Thinking Level", Category: &thought, CurrentValue: acp.SessionConfigValueId(s.effort), Options: acp.SessionConfigSelectOptions{Ungrouped: &levels}, Type: "select"}},
	}
}

func (f *fake) account() string {
	login, _ := readLogin(f.dir)
	return login.Email
}

func (f *fake) meta() acp.Meta {
	login, _ := readLogin(f.dir)
	return acp.Meta{"antigravity": json.RawMessage(fmt.Sprintf(`{"tier":{"name":%q}}`, login.Plan))}
}

func (f *fake) Initialize(ctx context.Context, _ acp.InitializeRequest) (acp.InitializeResponse, error) {
	script, _ := f.script()
	f.log(Entry{Method: "initialize", Home: f.dir})
	if script.StartGate != "" {
		waitForFile(ctx, script.StartGate)
	}
	if script.StartFail != "" {
		return acp.InitializeResponse{}, acp.NewInternalError(map[string]string{"error": script.StartFail})
	}
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentInfo:       &acp.Implementation{Name: "Fake Antigravity", Version: "0.0.1"},
		AuthMethods:     []acp.AuthMethod{},
		AgentCapabilities: acp.AgentCapabilities{LoadSession: true, PromptCapabilities: acp.PromptCapabilities{Image: script.Images}, SessionCapabilities: acp.SessionCapabilities{
			Fork: &acp.SessionForkCapabilities{}, Resume: &acp.SessionResumeCapabilities{}, Close: &acp.SessionCloseCapabilities{},
		}},
	}, nil
}

func (f *fake) NewSession(context.Context, acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	id, err := f.start(f.newID())
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	if err := os.WriteFile(f.conversationPath(string(id)), []byte("0"), 0o600); err != nil {
		return acp.NewSessionResponse{}, err
	}
	f.log(Entry{Method: "session/new", Session: string(id), System: f.system(), Account: f.account()})
	return acp.NewSessionResponse{SessionId: id, ConfigOptions: f.options(string(id)), Meta: f.meta()}, nil
}

func (f *fake) UnstableForkSession(_ context.Context, req acp.UnstableForkSessionRequest) (acp.UnstableForkSessionResponse, error) {
	data, err := os.ReadFile(f.conversationPath(string(req.SessionId)))
	if err != nil {
		return acp.UnstableForkSessionResponse{}, acp.NewInternalError(map[string]string{"error": "Failed to read session"})
	}
	copied := f.newID()
	if err := os.WriteFile(f.conversationPath(copied), data, 0o600); err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	id, err := f.start(copied)
	if err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	f.log(Entry{Method: "session/fork", Session: string(id), From: string(req.SessionId), System: f.system()})
	return acp.UnstableForkSessionResponse{SessionId: id, ConfigOptions: f.options(string(id)), Meta: f.meta()}, nil
}

func (f *fake) ResumeSession(_ context.Context, req acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	if _, err := os.Stat(f.conversationPath(string(req.SessionId))); err != nil {
		return acp.ResumeSessionResponse{}, acp.NewInternalError(map[string]string{"error": "Failed to read session"})
	}
	if _, err := f.start(string(req.SessionId)); err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	f.log(Entry{Method: "session/resume", Session: string(req.SessionId), Account: f.account()})
	return acp.ResumeSessionResponse{ConfigOptions: f.options(string(req.SessionId)), Meta: f.meta()}, nil
}

func (f *fake) CloseSession(_ context.Context, req acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	f.mu.Lock()
	delete(f.sessions, string(req.SessionId))
	f.mu.Unlock()
	f.log(Entry{Method: "session/close", Session: string(req.SessionId)})
	return acp.CloseSessionResponse{}, nil
}

func (f *fake) SetSessionConfigOption(_ context.Context, req acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	set := req.ValueId
	if set == nil {
		return acp.SetSessionConfigOptionResponse{}, acp.NewInvalidParams(nil)
	}
	f.mu.Lock()
	s := f.sessions[string(set.SessionId)]
	if s != nil {
		switch set.ConfigId {
		case "model":
			s.model = string(set.Value)
		case "thought_level":
			s.effort = string(set.Value)
		}
		s.set = true
	}
	f.mu.Unlock()
	if s == nil {
		return acp.SetSessionConfigOptionResponse{}, acp.NewRequestError(-32002, "Resource not found", nil)
	}
	f.log(Entry{Method: "session/set_config_option", Session: string(set.SessionId), Option: string(set.ConfigId), Value: string(set.Value)})
	return acp.SetSessionConfigOptionResponse{ConfigOptions: f.options(string(set.SessionId))}, nil
}

func (f *fake) Cancel(_ context.Context, req acp.CancelNotification) error {
	// Before the turn ends, after which a test may read the log.
	f.log(Entry{Method: "session/cancel", Session: string(req.SessionId)})
	var cancel context.CancelFunc
	f.mu.Lock()
	if s := f.sessions[string(req.SessionId)]; s != nil {
		cancel = s.cancel
	}
	f.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (f *fake) Prompt(ctx context.Context, req acp.PromptRequest) (acp.PromptResponse, error) {
	id := string(req.SessionId)
	var text, images []string
	for i, block := range req.Prompt {
		if block.Text != nil {
			text = append(text, block.Text.Text)
		}
		if block.Image != nil {
			_, format, err := image.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(block.Image.Data)))
			if err != nil || "image/"+format != block.Image.MimeType {
				return acp.PromptResponse{}, acp.NewRequestError(-32602, fmt.Sprintf("Invalid prompt: prompt[%d]: image: invalid %s payload", i, block.Image.MimeType), nil)
			}
			images = append(images, block.Image.MimeType)
		}
	}
	last := ""
	if len(text) > 0 {
		last = text[len(text)-1]
	}
	answer := make(chan outcome, 1)
	script, _ := f.script()
	f.mu.Lock()
	s := f.sessions[id]
	f.log(Entry{Method: "session/prompt", Session: id, Prompt: strings.Join(text, "\n"), Images: len(images), ImageTypes: images, Steer: s != nil && s.turn != nil && !script.QueueSteers})
	if s == nil {
		f.mu.Unlock()
		return acp.PromptResponse{}, acp.NewRequestError(-32002, "Resource not found", nil)
	}
	if s.turn != nil && script.RefuseSteers {
		f.mu.Unlock()
		return acp.PromptResponse{}, acp.NewInternalError(map[string]string{"error": "a prompt is already running"})
	}
	if t := s.turn; t != nil && script.QueueSteers {
		t.queued = append(t.queued, queuedPrompt{answer: answer, message: last})
		f.mu.Unlock()
		o := <-answer
		return o.resp, o.err
	}
	// A prompt while the conversation's turn runs steers it, as agy's does: the prompt the turn ran until then ends at once, and the turn goes on with this prompt's steps once its current step ends.
	if t := s.turn; t != nil {
		previous := t.answer
		t.answer, t.steer = answer, &last
		t.answered++
		previous <- outcome{resp: acp.PromptResponse{StopReason: acp.StopReasonEndTurn, Usage: promptUsage(t.answered)}}
		f.mu.Unlock()
		o := <-answer
		return o.resp, o.err
	}
	// Only session/cancel stops the turn: the connection cancels a prompt's request when a steer replaces it, which leaves agy's turn running.
	f.startTurnLocked(context.WithoutCancel(ctx), req.SessionId, s, &turn{answer: answer}, last)
	f.mu.Unlock()
	o := <-answer
	return o.resp, o.err
}

// startTurnLocked runs t as the conversation's turn, which session/cancel stops; f.mu is held.
func (f *fake) startTurnLocked(ctx context.Context, sessionID acp.SessionId, s *session, t *turn, message string) {
	turnCtx, cancel := context.WithCancel(ctx)
	s.cancel, s.turn = cancel, t
	go f.runTurn(turnCtx, cancel, sessionID, s, t, message)
}

// promptUsage is the usage the fake reports for its turn's nth answer, which differs from one answer to the next.
func promptUsage(n int) *acp.Usage {
	input, output := int64(100*n), int64(10*n)
	return &acp.Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output}
}

// runTurn plays a turn and answers the request the turn ends with.
func (f *fake) runTurn(ctx context.Context, cancel context.CancelFunc, sessionID acp.SessionId, s *session, t *turn, message string) {
	defer cancel()
	o := f.play(ctx, sessionID, s, t, message)
	f.mu.Lock()
	if s.turn == t {
		s.turn = nil
	}
	if o.err == nil && !o.requestFailed && o.resp.StopReason != acp.StopReasonCancelled {
		t.answered++
		o.resp.Usage = promptUsage(t.answered)
	}
	answer, ahead := t.answer, f.answers.written()+len(t.queued)
	// Before the answer, so a cancel sent once it arrives reaches the queued prompt's turn.
	if len(t.queued) > 0 {
		next := t.queued[0]
		f.startTurnLocked(context.WithoutCancel(ctx), sessionID, s, &turn{answer: next.answer, queued: t.queued[1:]}, next.message)
	}
	f.mu.Unlock()
	if script, _ := f.script(); script.AnswerAhead {
		f.answers.wait(ahead)
	}
	answer <- o
}

func (f *fake) play(ctx context.Context, sessionID acp.SessionId, s *session, t *turn, message string) outcome {
	id := string(sessionID)
	steps, err := f.steps(message)
	if err != nil {
		return outcome{err: err}
	}
	sendCtx := context.WithoutCancel(ctx)
	update := func(u acp.SessionUpdate) {
		_ = f.conn.SessionUpdate(sendCtx, acp.SessionNotification{SessionId: sessionID, Update: u})
	}
	// As agy does, each request reports the context it took once it ends: after its text and before its calls, or where the turn stops.
	requests, took, open := int64(0), int64(0), false
	usage := func(used int64, meta acp.Meta) {
		update(acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{Meta: meta, SessionUpdate: "usage_update", Size: 500000, Used: used}})
	}
	report := func() {
		used := ContextUsed + ContextGrowth*requests
		f.mu.Lock()
		s.context = used
		f.mu.Unlock()
		_ = os.WriteFile(f.conversationPath(id), []byte(strconv.FormatInt(used, 10)), 0o600)
		took += used
		usage(used, acp.Meta{"antigravity": json.RawMessage(fmt.Sprintf(`{"turnUsage":{"totalTokens":%d}}`, took))})
		requests, open = requests+1, false
	}
	f.mu.Lock()
	held, set := s.context, s.set
	s.set = false
	f.mu.Unlock()
	if set {
		usage(held, nil)
	}
	defer func() {
		if open {
			report()
		}
	}()
	n := 0
	for {
		steered, cancelled := false, false
		for _, step := range steps {
			if step.Late {
				<-ctx.Done()
			} else if cancelled {
				continue
			}
			switch {
			case step.Say != "" || step.Think != "":
				open = true
			case step.Call != "" || step.Own != "" || len(step.Batch) > 0 || step.FailRequest != "" && open:
				report()
			}
			if err := f.step(ctx, id, n, step, update); err != nil {
				return outcome{err: err}
			}
			n++
			if ctx.Err() != nil {
				cancelled = true
				continue
			}
			if step.Stop != "" {
				return outcome{resp: acp.PromptResponse{StopReason: step.Stop}}
			}
			if step.FailRequest != "" {
				// agy never answers a steer it took while the request that failed was under way, until it's cancelled.
				if _, steered := f.steered(s, t, true); steered {
					<-ctx.Done()
					return outcome{resp: acp.PromptResponse{StopReason: acp.StopReasonCancelled}}
				}
				return outcome{resp: acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, requestFailed: true}
			}
			if message, steered = f.steered(s, t, false); steered {
				break
			}
		}
		if cancelled {
			return outcome{resp: acp.PromptResponse{StopReason: acp.StopReasonCancelled}}
		}
		if !steered {
			if message, steered = f.steered(s, t, true); !steered {
				return outcome{resp: acp.PromptResponse{StopReason: acp.StopReasonEndTurn}}
			}
		}
		if steps, err = f.steps(message); err != nil {
			return outcome{err: err}
		}
	}
}

// steered takes up the turn's latest steer, whose steps replace those left. With none, a turn ending takes no more.
func (f *fake) steered(s *session, t *turn, ending bool) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t.steer != nil {
		message := *t.steer
		t.steer = nil
		return message, true
	}
	if ending && s.turn == t {
		s.turn = nil
	}
	return "", false
}

// step does one step of a turn, naming its calls after n, the turn's count of steps before it.
func (f *fake) step(ctx context.Context, id string, n int, step Step, update func(acp.SessionUpdate)) error {
	switch {
	case step.Say != "":
		update(acp.UpdateAgentMessageText(step.Say))
	case step.Think != "":
		update(acp.UpdateAgentThoughtText(step.Think))
	case step.Own != "":
		update(acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{SessionUpdate: "tool_call", ToolCallId: acp.ToolCallId(fmt.Sprintf("own_%s_%d", id, n)), Name: &step.Own, Title: step.Own,
			Kind: acp.ToolKindOther, Status: acp.ToolCallStatusCompleted, RawInput: json.RawMessage(`{}`), Content: []acp.ToolCallContent{acp.ToolContent(acp.TextBlock(step.OwnResult))}}})
	case step.Call != "":
		callID := acp.ToolCallId(fmt.Sprintf("call_%s_%d", id, n))
		if !step.Unannounced {
			announce(callID, step, update)
		}
		return f.call(ctx, id, callID, step, update)
	case len(step.Batch) > 0:
		ids := make([]acp.ToolCallId, len(step.Batch))
		for i, call := range step.Batch {
			ids[i] = acp.ToolCallId(fmt.Sprintf("call_%s_%d_%d", id, n, i))
			if !call.Unannounced {
				announce(ids[i], call, update)
			}
		}
		// piko answers a request once it has handled every update before it, so it knows each of the calls before it runs the first.
		if _, err := f.conn.RequestPermission(ctx, acp.RequestPermissionRequest{SessionId: acp.SessionId(id), ToolCall: acp.ToolCallUpdate{ToolCallId: ids[0]}}); err != nil && ctx.Err() == nil {
			return err
		}
		for i, call := range step.Batch {
			if call.Refuse != "" {
				update(acp.SessionUpdate{ToolCallUpdate: &acp.SessionToolCallUpdate{SessionUpdate: "tool_call_update", ToolCallId: ids[i],
					Status: acp.PatchSet(acp.ToolCallStatusFailed), Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(call.Refuse))})}})
				continue
			}
			if err := f.call(ctx, id, ids[i], call, update); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return nil
			default:
			}
		}
	case step.Wait:
		<-ctx.Done()
	case step.FailRequest != "":
		if step.Gate != "" {
			waitForFile(ctx, step.Gate)
		}
		update(acp.UpdateAgentMessageText("\n⚠ " + step.FailRequest + "\n"))
	case step.Gate != "":
		waitForFile(ctx, step.Gate)
	case step.Fail != "":
		return acp.NewInternalError(map[string]string{"error": step.Fail})
	}
	return nil
}

// waitForFile waits until a file exists at path or ctx ends.
func waitForFile(ctx context.Context, path string) {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

func (f *fake) script() (Script, error) {
	var script Script
	path := f.env[ScriptEnv]
	if path == "" {
		return script, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return script, err
	}
	err = json.Unmarshal(data, &script)
	return script, err
}

func (f *fake) steps(message string) ([]Step, error) {
	script, err := f.script()
	if err != nil {
		return nil, err
	}
	for _, rule := range script.Rules {
		if strings.Contains(message, rule.When) {
			return rule.Steps, nil
		}
	}
	if script.Default != nil {
		return script.Default, nil
	}
	return []Step{{Say: "ok"}}, nil
}

// announce reports a call as agy does before it makes it, with the summary agy adds to its arguments.
func announce(callID acp.ToolCallId, step Step, update func(acp.SessionUpdate)) {
	function := antigravity.FunctionName(step.Call)
	args := step.Args
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	var announced map[string]any
	_ = json.Unmarshal(args, &announced)
	announced["toolSummary"] = "Run " + step.Call
	raw, _ := json.Marshal(announced)
	update(acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{SessionUpdate: "tool_call", ToolCallId: callID, Name: &function, Title: "Run " + function, Kind: acp.ToolKindOther, Status: acp.ToolCallStatusInProgress, RawInput: raw}})
}

// call runs one of piko's tools over the MCP server piko configured, reporting its result as agy does, and logs it.
func (f *fake) call(ctx context.Context, sessionID string, callID acp.ToolCallId, step Step, update func(acp.SessionUpdate)) error {
	result, images, err := f.run(ctx, callID, step, update)
	if err != nil {
		return err
	}
	f.log(Entry{Method: "tool", Session: sessionID, Value: step.Call, Result: result, Images: len(images), ImageTypes: images})
	return nil
}

func (f *fake) run(ctx context.Context, callID acp.ToolCallId, step Step, update func(acp.SessionUpdate)) (string, []string, error) {
	var config struct {
		MCPServers map[string]struct {
			ServerURL string            `json:"serverUrl"`
			Headers   map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	data, err := os.ReadFile(filepath.Join(f.dir, "config", "mcp_config.json"))
	if err != nil {
		return "", nil, err
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return "", nil, err
	}
	server, ok := config.MCPServers["pw"]
	if !ok {
		return "", nil, errors.New("piko configured no tool server")
	}
	function := antigravity.FunctionName(step.Call)
	args := step.Args
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "fake-agy", Version: "0"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: server.ServerURL, HTTPClient: &http.Client{Transport: headerTransport(server.Headers)}, MaxRetries: -1}
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return "", nil, err
	}
	defer cs.Close()
	var arguments map[string]any
	_ = json.Unmarshal(args, &arguments)
	result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: strings.TrimPrefix(function, antigravity.ToolPrefix), Arguments: arguments})
	if err != nil {
		if ctx.Err() != nil {
			return "", nil, nil
		}
		return "", nil, err
	}
	var text, images []string
	for _, content := range result.Content {
		switch c := content.(type) {
		case *mcp.TextContent:
			text = append(text, c.Text)
		case *mcp.ImageContent:
			images = append(images, c.MIMEType)
		}
	}
	joined := strings.Join(text, "\n")
	status := acp.ToolCallStatusCompleted
	if result.IsError {
		status = acp.ToolCallStatusFailed
	}
	if !step.Unannounced {
		update(acp.SessionUpdate{ToolCallUpdate: &acp.SessionToolCallUpdate{SessionUpdate: "tool_call_update", ToolCallId: callID,
			Status: acp.PatchSet(status), Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(joined))})}})
	}
	return joined, images, nil
}

func environ() map[string]string {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	return env
}

type headerTransport map[string]string

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for name, value := range h {
		r.Header.Set(name, value)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (f *fake) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}

func (f *fake) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, nil
}

func (f *fake) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionDelete)
}

func (f *fake) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, nil
}

func (f *fake) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, nil
}
