package antigravity

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image/gif"
	"image/png"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/parallelworks/piko/internal/bridgetool"
	"github.com/parallelworks/piko/procgroup"
)

// Binary is the Antigravity CLI's command.
const Binary = "agy"

type Config struct {
	Binary string
	Home   Home
	// Env is the process's environment, os.Environ when nil.
	Env []string
	// Version names piko to agy.
	Version string
}

// Process is one agy acp process serving one piko session's conversations.
type Process struct {
	cmd    *exec.Cmd
	stdin  *input
	conn   *acp.ClientSideConnection
	client *client
	home   Home
	exited chan struct{}
	stderr *tail
	err    error
	mu     sync.Mutex
	// turns are the turns Prompt runs, by session, which Steer adds prompts to.
	turns map[string]*turn
	// Agent is the version agy reported.
	Agent string
	// Images reports agy taking images in a prompt.
	Images bool
}

// Start runs agy and agrees the protocol with it; the process lasts until Shutdown or ctx ends.
func Start(ctx context.Context, cfg Config) (*Process, error) {
	binary := executable(cmp.Or(cfg.Binary, Binary))
	cmd := exec.CommandContext(ctx, binary, "acp", "--gemini-dir", string(cfg.Home), "--agent", agentName)
	cmd.Cancel = func() error { return procgroup.Interrupt(cmd) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = cfg.Home.Workspace()
	env := cfg.Env
	if env == nil {
		env = os.Environ()
	}
	// piko's tool server listens on loopback, which a proxy must not carry its token to.
	cmd.Env = bridgetool.BypassProxy(env, "127.0.0.1")
	procgroup.Set(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &Process{cmd: cmd, stdin: &input{WriteCloser: stdin, broken: make(chan struct{})}, client: newClient(), home: cfg.Home, exited: make(chan struct{}), stderr: &tail{limit: 8 << 10}, turns: map[string]*turn{}}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotInstalled
		}
		return nil, err
	}
	go func() {
		err := cmd.Wait()
		_ = procgroup.Kill(cmd)
		p.err = err
		close(p.exited)
	}()
	p.conn = acp.NewClientSideConnection(p.client, p.stdin, stdout)
	p.conn.SetLogger(slog.New(slog.DiscardHandler))
	// The connection can close under an agy that goes on, as over a message too long to read, which then answers nothing more.
	go func() {
		select {
		case <-p.conn.Done():
		case <-p.stdin.broken:
		}
		p.Shutdown()
	}()
	startCtx, cancel := context.WithTimeoutCause(ctx, 30*time.Second, errStartTimeout)
	defer cancel()
	init, err := p.conn.Initialize(startCtx, acp.InitializeRequest{
		ProtocolVersion: acp.ProtocolVersionNumber,
		ClientInfo:      &acp.Implementation{Name: "piko", Version: cmp.Or(cfg.Version, "dev")},
	})
	if err != nil {
		// Before shutting agy down, which would pass for it stopping on its own.
		err = p.failure("start Antigravity", err)
		p.Shutdown()
		return nil, err
	}
	if init.ProtocolVersion != acp.ProtocolVersionNumber {
		p.Shutdown()
		return nil, fmt.Errorf("Antigravity speaks ACP version %d; piko speaks version %d", init.ProtocolVersion, acp.ProtocolVersionNumber)
	}
	sessions := init.AgentCapabilities.SessionCapabilities
	if sessions.Fork == nil || sessions.Resume == nil || sessions.Close == nil {
		p.Shutdown()
		return nil, errors.New("this Antigravity CLI can't fork, resume and close sessions over ACP; update it with `agy update`")
	}
	if init.AgentInfo != nil {
		p.Agent = init.AgentInfo.Version
	}
	p.Images = init.AgentCapabilities.PromptCapabilities.Image
	return p, nil
}

// Installed is ErrNotInstalled when agy can't be found.
func Installed(binary string) error {
	if _, err := exec.LookPath(executable(cmp.Or(binary, Binary))); err != nil {
		return ErrNotInstalled
	}
	return nil
}

// executable finds agy where its installer puts it, which a daemon's PATH may leave out.
func executable(name string) string {
	if name != Binary {
		return name
	}
	if _, err := exec.LookPath(name); err == nil {
		return name
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return name
	}
	if installed, err := exec.LookPath(filepath.Join(home, ".local", "bin", name)); err == nil {
		return installed
	}
	return name
}

// Exited closes when agy does.
func (p *Process) Exited() <-chan struct{} { return p.exited }

func (p *Process) Shutdown() {
	select {
	case <-p.exited:
		return
	default:
	}
	_ = p.stdin.Close()
	select {
	case <-p.exited:
	case <-time.After(2 * time.Second):
		_ = procgroup.Kill(p.cmd)
		<-p.exited
	}
}

// failure explains err, including why agy exited if it did.
func (p *Process) failure(action string, err error) error {
	select {
	case <-p.exited:
	case <-p.conn.Done():
		// The connection closes just before agy is seen to exit, or before Start has it shut down.
		<-p.exited
	case <-p.stdin.broken:
		<-p.exited
	default:
		return classify(err)
	}
	detail := strings.TrimSpace(p.stderr.String())
	if detail == "" && p.err != nil {
		detail = p.err.Error()
	}
	if detail == "" {
		detail = "it exited"
	}
	return fmt.Errorf("%s: %w (%s)", action, ErrExited, detail)
}

// Session is a conversation agy holds, and its options at the time.
type Session struct {
	ID      string
	Options Options
	// Plan is the Google AI plan agy reported for the account, such as "Google AI Ultra".
	Plan string
}

func (p *Process) New(ctx context.Context) (Session, error) {
	resp, err := p.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: p.home.Workspace(), McpServers: []acp.McpServer{}})
	if err != nil {
		return Session{}, p.failure("start an Antigravity session", err)
	}
	return Session{ID: string(resp.SessionId), Options: parseOptions(resp.ConfigOptions), Plan: planName(resp.Meta)}, nil
}

// Fork copies a conversation into a new one, which takes the agent's current system prompt.
func (p *Process) Fork(ctx context.Context, id string) (Session, error) {
	resp, err := p.conn.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: acp.SessionId(id), Cwd: p.home.Workspace(), McpServers: []acp.McpServer{}})
	if err != nil {
		return Session{}, p.failure("fork an Antigravity session", err)
	}
	return Session{ID: string(resp.SessionId), Options: parseOptions(resp.ConfigOptions), Plan: planName(resp.Meta)}, nil
}

// Resume reopens a conversation this home holds, such as after agy restarted.
func (p *Process) Resume(ctx context.Context, id string) (Session, error) {
	resp, err := p.conn.ResumeSession(ctx, acp.ResumeSessionRequest{SessionId: acp.SessionId(id), Cwd: p.home.Workspace(), McpServers: []acp.McpServer{}})
	if err != nil {
		return Session{}, p.failure("resume an Antigravity session", err)
	}
	return Session{ID: id, Options: parseOptions(resp.ConfigOptions), Plan: planName(resp.Meta)}, nil
}

func (p *Process) Close(ctx context.Context, id string) error {
	if _, err := p.conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: acp.SessionId(id)}); err != nil {
		return p.failure("close an Antigravity session", err)
	}
	return nil
}

// Set chooses value for the session's option and returns all its options, which can change with it.
func (p *Process) Set(ctx context.Context, id string, option Option, value string) (Options, error) {
	resp, err := p.conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{
		SessionId: acp.SessionId(id), ConfigId: acp.SessionConfigId(option), Value: acp.SessionConfigValueId(value),
	}})
	if err != nil {
		return Options{}, p.failure("change the Antigravity session's "+string(option), err)
	}
	return parseOptions(resp.ConfigOptions), nil
}

// cancelGrace is how long a cancelled turn has to stop on its own before piko stops waiting for it.
const cancelGrace = 5 * time.Second

// Prompt runs one turn, handing each of the session's updates to update until it ends. When ctx ends, it asks agy to stop the turn and returns ctx's cause; an agy that hasn't stopped after cancelGrace is shut down, so the turn's tool calls can't reach a later one. A turn Steer added prompts to ends when agy answers the last of them, and its usage is that of every prompt.
func (p *Process) Prompt(ctx context.Context, id string, prompt []acp.ContentBlock, update func(acp.SessionUpdate)) (acp.PromptResponse, error) {
	// Before the check below, since a replay's GIFs take long enough to convert for the turn to be stopped meanwhile.
	prompt = withoutGIFs(prompt)
	// A cancel sent before the prompt reaches no turn, so agy would run it to the end.
	if ctx.Err() != nil {
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, context.Cause(ctx)
	}
	p.client.listen(id, update)
	defer p.client.listen(id, nil)
	callCtx, cancelCall := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelCall()
	stopping := context.AfterFunc(ctx, func() {
		// Apart, as an agy that stopped reading holds up every write until Shutdown closes its input.
		go p.cancel(ctx, id)
		timer := time.NewTimer(cancelGrace)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancelCall()
			p.Shutdown()
		case <-callCtx.Done():
		}
	})
	defer stopping()
	t := &turn{ctx: ctx, callCtx: callCtx, answers: make(chan answer), over: make(chan struct{})}
	defer close(t.over)
	p.mu.Lock()
	p.turns[id] = t
	p.send(id, t, prompt)
	p.mu.Unlock()
	defer p.endTurn(id, t)
	resp, err := p.await(id, t)
	// agy answers a cancelled turn with a cancelled stop and no error, which is still the turn ctx ended.
	if ctx.Err() != nil {
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled, Usage: resp.Usage}, context.Cause(ctx)
	}
	// The prompts agy answered before the turn failed still cost their usage.
	if err == nil && resp.StopReason == "" {
		return acp.PromptResponse{Usage: resp.Usage}, p.failure("run the Antigravity turn", ErrExited)
	}
	if err != nil {
		return acp.PromptResponse{Usage: resp.Usage}, p.failure("run the Antigravity turn", err)
	}
	return resp, nil
}

func (p *Process) cancel(ctx context.Context, id string) {
	_ = p.conn.Cancel(context.WithoutCancel(ctx), acp.CancelNotification{SessionId: acp.SessionId(id)})
}

// steerAckWait bounds how long Steer waits for agy to take a steer. An agy that only queues the prompt still runs it, as a turn of its own once this one ends.
const steerAckWait = 2 * time.Second

// Steer sends prompt to the turn Prompt runs in session id, which agy reads before its next step as the user's message in the same turn. agy takes it by answering the prompt it ran until then, which Steer waits for, so a tool result sent after Steer returns reaches agy after the steer.
func (p *Process) Steer(ctx context.Context, id string, prompt []acp.ContentBlock) error {
	prompt = withoutGIFs(prompt)
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	p.mu.Lock()
	t := p.turns[id]
	// A turn being cancelled has nothing to take the prompt, which agy would run as a turn of its own.
	if t == nil || t.ctx.Err() != nil {
		p.mu.Unlock()
		return ErrNoTurn
	}
	previous := t.prompts[len(t.prompts)-1]
	select {
	case <-previous.done:
		p.mu.Unlock()
		return ErrNoTurn
	default:
	}
	next := p.send(id, t, prompt)
	p.mu.Unlock()
	timer := time.NewTimer(steerAckWait)
	defer timer.Stop()
	select {
	case <-previous.done:
		return nil
	case <-next.done:
		// agy answered the steer while the prompt before it still ran, so it refused it.
		return p.failure("steer the Antigravity turn", cmp.Or(next.err, errSteerRefused))
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-p.exited:
		return p.failure("steer the Antigravity turn", ErrExited)
	}
}

// turn is a turn Prompt runs on ctx, and the prompts sent to it.
type turn struct {
	ctx context.Context
	// callCtx is what each prompt's request runs on, which outlasts ctx by cancelGrace.
	callCtx context.Context
	prompts []*sentPrompt
	answers chan answer
	// over closes when Prompt returns, so an answer it no longer waits for is let go.
	over chan struct{}
}

// sentPrompt is a prompt sent to a turn; done closes once agy answers it, after err is set.
type sentPrompt struct {
	done chan struct{}
	err  error
}

type answer struct {
	resp acp.PromptResponse
	err  error
}

// send sends the turn its next prompt; p.mu is held.
func (p *Process) send(id string, t *turn, prompt []acp.ContentBlock) *sentPrompt {
	sent := &sentPrompt{done: make(chan struct{})}
	t.prompts = append(t.prompts, sent)
	prompt = literal(withinMediaLimit(prompt))
	go func() {
		resp, err := p.conn.Prompt(t.callCtx, acp.PromptRequest{SessionId: acp.SessionId(id), Prompt: prompt})
		sent.err = err
		close(sent.done)
		select {
		case t.answers <- answer{resp: resp, err: err}:
		case <-t.over:
		}
	}()
	return sent
}

const mimeGIF = "image/gif"

// GIFLeftOut stands in for a GIF StillImage can't read.
const GIFLeftOut = "[A GIF was left out here: piko couldn't read it.]"

// StillImage is an image in a format every model agy offers takes: a GIF's first frame as a PNG, as Gemini models take no GIF, and any other image as it is; false for a GIF that can't be read.
func StillImage(data []byte, mime string) ([]byte, string, bool) {
	if mime != mimeGIF {
		return data, mime, true
	}
	frame, err := gif.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", false
	}
	var still bytes.Buffer
	if png.Encode(&still, frame) != nil {
		return nil, "", false
	}
	return still.Bytes(), "image/png", true
}

// withoutGIFs is prompt with each GIF as its StillImage, or a note in place of one that has none: a GIF in the history piko replays would fail every later turn too.
func withoutGIFs(prompt []acp.ContentBlock) []acp.ContentBlock {
	var converted []acp.ContentBlock
	for i, block := range prompt {
		if block.Image == nil || block.Image.MimeType != mimeGIF {
			continue
		}
		if converted == nil {
			converted = slices.Clone(prompt)
		}
		converted[i] = acp.TextBlock(GIFLeftOut)
		data, err := base64.StdEncoding.DecodeString(block.Image.Data)
		if err != nil {
			continue
		}
		if still, mime, ok := StillImage(data, mimeGIF); ok {
			converted[i] = acp.ImageBlock(base64.StdEncoding.EncodeToString(still), mime)
		}
	}
	if converted == nil {
		return prompt
	}
	return converted
}

// promptMediaLimit is how many bytes of images agy takes in one prompt, past which it refuses the whole prompt.
const promptMediaLimit = 30 << 20

const imageLeftOut = "[An image was left out here: Antigravity takes 30 MB of images at most in one message.]"

// withinMediaLimit is prompt with a note in place of each image that doesn't fit promptMediaLimit beside those after it.
func withinMediaLimit(prompt []acp.ContentBlock) []acp.ContentBlock {
	total := 0
	var fit []acp.ContentBlock
	for i, block := range slices.Backward(prompt) {
		if block.Image == nil {
			continue
		}
		if total += base64.StdEncoding.DecodedLen(len(block.Image.Data)); total <= promptMediaLimit {
			continue
		}
		if fit == nil {
			fit = slices.Clone(prompt)
		}
		fit[i] = acp.TextBlock(imageLeftOut)
	}
	if fit == nil {
		return prompt
	}
	return fit
}

// opensWithCommand reports text opening with a word as agy's slash commands and skills do, such as /compact or /learn, which agy runs itself in place of passing the prompt to the model; blank is text with no word. agy takes any Unicode space, such as a non-breaking one, as a space, as strings.Fields does.
func opensWithCommand(text string) (command, blank bool) {
	for word := range strings.FieldsSeq(text) {
		return len(word) > 1 && word[0] == '/' && !strings.Contains(word[1:], "/"), false
	}
	return false, true
}

// zeroWidthSpace goes ahead of a slash that would open one of agy's commands, which leaves the text the model reads as it was.
const zeroWidthSpace = string(rune(0x200B))

// literal is prompt with its first text kept from opening as one of agy's commands, which agy has no switch to turn off: piko's prompts are only ever for the model.
func literal(prompt []acp.ContentBlock) []acp.ContentBlock {
	for i, block := range prompt {
		if block.Text == nil {
			continue
		}
		command, blank := opensWithCommand(block.Text.Text)
		if blank {
			continue
		}
		if !command {
			return prompt
		}
		text := *block.Text
		text.Text = zeroWidthSpace + text.Text
		prompt = slices.Clone(prompt)
		prompt[i] = acp.ContentBlock{Text: &text}
		return prompt
	}
	return prompt
}

// await is the answer agy gave last, once it answered every prompt of the turn, with the usage of them all; or what the turn had once agy exited. agy answers the prompt before a steer it takes at once, so the last answer is the last prompt's, or that of the prompt before a steer it refused.
func (p *Process) await(id string, t *turn) (acp.PromptResponse, error) {
	var usage *acp.Usage
	answered := 0
	for {
		select {
		case a := <-t.answers:
			answered++
			usage = addUsage(usage, a.resp.Usage)
			if p.answeredAll(id, t, answered) {
				a.resp.Usage = usage
				return a.resp, a.err
			}
			// A steer agy only queued, or read after the cancel, runs as a turn of its own once the cancelled prompt ends, which that cancel didn't reach.
			if t.ctx.Err() != nil {
				p.cancel(t.ctx, id)
			}
		case <-p.exited:
			return acp.PromptResponse{Usage: usage}, nil
		}
	}
}

// answeredAll reports whether agy answered every prompt sent to the turn, which ends it, so no later steer joins it.
func (p *Process) answeredAll(id string, t *turn, answered int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if answered < len(t.prompts) {
		return false
	}
	p.endTurnLocked(id, t)
	return true
}

func (p *Process) endTurn(id string, t *turn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.endTurnLocked(id, t)
}

func (p *Process) endTurnLocked(id string, t *turn) {
	if p.turns[id] == t {
		delete(p.turns, id)
	}
}

// addUsage sums two answers' usage, keeping a count neither reports unreported.
func addUsage(a, b *acp.Usage) *acp.Usage {
	if a == nil || b == nil {
		return cmp.Or(a, b)
	}
	return &acp.Usage{
		InputTokens: a.InputTokens + b.InputTokens, OutputTokens: a.OutputTokens + b.OutputTokens, TotalTokens: a.TotalTokens + b.TotalTokens,
		CachedReadTokens: addCount(a.CachedReadTokens, b.CachedReadTokens), CachedWriteTokens: addCount(a.CachedWriteTokens, b.CachedWriteTokens),
		ThoughtTokens: addCount(a.ThoughtTokens, b.ThoughtTokens),
	}
}

func addCount(a, b *int64) *int64 {
	if a == nil || b == nil {
		return cmp.Or(a, b)
	}
	return new(*a + *b)
}

// input is agy's stdin. A write to an agy that is gone can fail before the connection closes, with an error that reads as agy's answer.
type input struct {
	io.WriteCloser
	// broken closes at the first write that fails.
	broken chan struct{}
	once   sync.Once
}

func (i *input) Write(b []byte) (int, error) {
	n, err := i.WriteCloser.Write(b)
	if err != nil {
		i.once.Do(func() { close(i.broken) })
	}
	return n, err
}

// tail keeps the end of what a process wrote.
type tail struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, b...)
	if extra := len(t.data) - t.limit; extra > 0 {
		t.data = t.data[extra:]
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.data)
}
