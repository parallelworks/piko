package antigravity

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // register the decoders of the formats agy takes
	_ "image/jpeg"
	_ "image/png"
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
	_ "golang.org/x/image/webp"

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
	// accountHome is the home folder of the account agy runs as, "" for the user's own login.
	accountHome string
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
	releaseLogin, err := cfg.Home.holdLogin(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("give Antigravity the account's sign-in: %w", err)
	}
	started := false
	defer func() {
		if !started {
			releaseLogin()
		}
	}()
	cmd := cfg.command(ctx, "acp", "--gemini-dir", string(cfg.Home), "--agent", agentName)
	cmd.Cancel = func() error { return procgroup.Interrupt(cmd) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = cfg.Home.Workspace()
	// piko's tool server listens on loopback, which a proxy must not carry its token to.
	cmd.Env = bridgetool.BypassProxy(cmd.Env, "127.0.0.1")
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
	started = true
	go func() {
		err := cmd.Wait()
		_ = procgroup.Kill(cmd)
		releaseLogin()
		p.err = err
		close(p.exited)
	}()
	p.connect(stdout)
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

// connect speaks to agy over the process's input and out, what agy writes.
func (p *Process) connect(out io.Reader) {
	p.conn = acp.NewClientSideConnection(p.client, p.stdin, newOutput(out, p.client.expects))
	p.conn.SetLogger(slog.New(slog.DiscardHandler))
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

// failure explains err, including why agy exited if it did, unless agy said itself what went wrong.
func (p *Process) failure(action string, err error) error {
	if answer, ok := errors.AsType[answerError](err); ok {
		return classify(answer.error)
	}
	// The connection never makes up either of these, so they are agy's own, even when it stops right after.
	if own := classify(err); errors.Is(own, ErrSignInRequired) || errors.Is(own, ErrNotFound) {
		return own
	}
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
	// Before the check below, since a replay's images take long enough to decode for the turn to be stopped meanwhile.
	prompt = readableImages(prompt)
	// A cancel sent before the prompt reaches no turn, so agy would run it to the end.
	if ctx.Err() != nil {
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, context.Cause(ctx)
	}
	turnCtx, giveUp := context.WithCancel(ctx)
	defer giveUp()
	callCtx, cancelCall := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelCall()
	t := &turn{ctx: turnCtx, callCtx: callCtx, returned: make(chan struct{}), over: make(chan struct{})}
	defer close(t.over)
	t.replies = &replyUpdates{next: update, unanswered: func() {
		if p.steered(t) {
			giveUp()
		}
	}}
	p.client.listen(id, t.replies.update)
	defer p.client.listen(id, nil)
	stopping := context.AfterFunc(turnCtx, func() {
		// Apart, as an agy that stopped reading holds up every write until Shutdown closes its input.
		go p.cancel(callCtx, id)
		timer := time.NewTimer(cancelGrace)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancelCall()
			p.Shutdown()
		case <-callCtx.Done():
		}
	})
	p.mu.Lock()
	p.turns[id] = t
	p.send(id, t, prompt)
	p.mu.Unlock()
	defer p.endTurn(id, t)
	resp, err := p.await(id, t)
	// Before the check for a stop below: a cancel that starts after it can reach agy during the conversation's next turn.
	stopping()
	failed := t.replies.end()
	// agy answers a cancelled turn with a cancelled stop and no error, which is still the turn ctx ended.
	if ctx.Err() != nil {
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled, Usage: resp.Usage}, context.Cause(ctx)
	}
	// The prompts agy answered before the turn failed still cost their usage.
	if failed != nil && (err == nil || turnCtx.Err() != nil) {
		return acp.PromptResponse{Usage: resp.Usage}, failed
	}
	if err == nil && resp.StopReason == "" {
		return acp.PromptResponse{Usage: resp.Usage}, p.failure("run the Antigravity turn", ErrExited)
	}
	if err != nil {
		return acp.PromptResponse{Usage: resp.Usage}, p.failure("run the Antigravity turn", err)
	}
	return resp, nil
}

// cancelAgain is how long a cancelled turn has before it's cancelled again.
const cancelAgain = 250 * time.Millisecond

// cancel asks agy to stop the session's turn until turn, its context, ends. One cancel can reach no turn, as when it overtakes a long prompt still being encoded, or miss one: a steer agy only queued, or read after the cancel, runs as a turn of its own once the cancelled prompt ends.
func (p *Process) cancel(turn context.Context, id string) {
	again := time.NewTicker(cancelAgain)
	defer again.Stop()
	for turn.Err() == nil {
		_ = p.conn.Cancel(context.WithoutCancel(turn), acp.CancelNotification{SessionId: acp.SessionId(id)})
		select {
		case <-again.C:
		case <-turn.Done():
		}
	}
}

// steerAckWait bounds how long Steer waits for agy to take a steer before it counts as queued.
const steerAckWait = 2 * time.Second

// Steer sends prompt to the turn Prompt runs in session id, which agy reads before its next step as the user's message in the same turn. agy takes it by answering the prompt it ran until then, which Steer waits for, so a tool result sent after Steer returns reaches agy after the steer.
//
// queued reports an agy that hasn't taken it by then, as one that runs it as a turn of its own once this one ends. moved then runs once agy goes on to it, after every update of the reply before it and ahead of any after that, unless the turn is stopped, agy exits or agy refuses it first. agy's updates wait for moved to return.
func (p *Process) Steer(ctx context.Context, id string, prompt []acp.ContentBlock, moved func()) (queued bool, err error) {
	prompt = readableImages(prompt)
	if ctx.Err() != nil {
		return false, context.Cause(ctx)
	}
	p.mu.Lock()
	t := p.turns[id]
	// A turn being cancelled has nothing to take the prompt, which agy would run as a turn of its own.
	if t == nil || t.ctx.Err() != nil {
		p.mu.Unlock()
		return false, ErrNoTurn
	}
	previous := t.prompts[len(t.prompts)-1]
	if !previous.waits() {
		p.mu.Unlock()
		return false, ErrNoTurn
	}
	at := len(t.prompts)
	next := p.send(id, t, prompt)
	p.mu.Unlock()
	timer := time.NewTimer(steerAckWait)
	defer timer.Stop()
	exited := false
	select {
	case <-previous.done:
	case <-timer.C:
	case <-next.done:
	case <-ctx.Done():
		return false, context.Cause(ctx)
	case <-p.exited:
		exited = true
		p.handleRest()
	}
	// Whichever the wait ended on, agy can have answered more of the prompts by now.
	p.mu.Lock()
	refused := next.refused
	// The prompt just before can be a queued steer agy refused while an earlier prompt still runs.
	taken := !refused && t.reached() >= at
	if !refused && !taken && !exited {
		next.moved = moved
	}
	p.mu.Unlock()
	switch {
	case refused:
		return false, p.failure("steer the Antigravity turn", cmp.Or(next.err, errSteerRefused))
	case taken:
		return false, nil
	case exited:
		return false, p.failure("steer the Antigravity turn", ErrExited)
	}
	return true, nil
}

// moveOn runs moved for each queued steer agy has gone on to, in the order they were sent.
func (p *Process) moveOn(t *turn) {
	p.mu.Lock()
	var moved []func()
	for _, sent := range t.prompts[:t.reached()+1] {
		if sent.moved != nil && !sent.refused && t.ctx.Err() == nil {
			moved = append(moved, sent.moved)
			sent.moved = nil
		}
	}
	p.mu.Unlock()
	for _, run := range moved {
		run()
	}
}

// turn is a turn Prompt runs on ctx, and the prompts sent to it.
type turn struct {
	ctx context.Context
	// callCtx is what each prompt's request runs on, which outlasts ctx by cancelGrace.
	callCtx context.Context
	prompts []*sentPrompt
	// returned gets a value as each prompt's request returns.
	returned chan struct{}
	replies  *replyUpdates
	// over closes when Prompt returns, so a request it no longer waits for is let go.
	over chan struct{}
}

// reached is the index of the furthest prompt agy went on to: the one after the last it took and answered, or that one when it refused the rest. A steer's answer can overtake those before it, which agy is past all the same.
func (t *turn) reached() int {
	at := 0
	for i, sent := range t.prompts {
		if sent.refused {
			continue
		}
		at = i
		if sent.waits() && !slices.ContainsFunc(t.prompts[i+1:], (*sentPrompt).taken) {
			break
		}
	}
	return at
}

// sentPrompt is a prompt sent to a turn; done closes once agy answers it, after resp or err is set.
type sentPrompt struct {
	done chan struct{}
	resp acp.PromptResponse
	err  error
	// refused marks a steer agy failed or cancelled before it went on to it.
	refused bool
	// moved is what a queued steer runs once agy goes on to it.
	moved func()
}

// waits reports a prompt agy hasn't answered.
func (s *sentPrompt) waits() bool {
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// taken reports a prompt agy answered without refusing it.
func (s *sentPrompt) taken() bool { return !s.waits() && !s.refused }

// send sends the turn its next prompt; p.mu is held.
func (p *Process) send(id string, t *turn, prompt []acp.ContentBlock) *sentPrompt {
	sent := &sentPrompt{done: make(chan struct{})}
	t.prompts = append(t.prompts, sent)
	prompt = literal(withinMediaLimit(prompt))
	go func() {
		resp, err := p.ask(t, sent, acp.PromptRequest{SessionId: acp.SessionId(id), Prompt: prompt})
		// A closed connection's error is no answer of agy's.
		if err == nil || !p.outputEnded() {
			p.answered(t, sent, resp, err)
		}
		select {
		case t.returned <- struct{}{}:
		case <-t.over:
		}
	}()
	return sent
}

// ask sends one of the turn's prompts and returns agy's answer, which is recorded in its place among agy's updates. Prompts are written one at a time, so the ID input reads off one is this one's.
func (p *Process) ask(t *turn, sent *sentPrompt, request acp.PromptRequest) (acp.PromptResponse, error) {
	p.stdin.asking.Lock()
	written := sync.OnceFunc(p.stdin.asking.Unlock)
	defer written()
	p.stdin.asked = func(id string) {
		p.client.expect(id, func(resp acp.PromptResponse, err error) { p.answered(t, sent, resp, err) })
		written()
	}
	return p.conn.Prompt(t.callCtx, request)
}

// outputEnded reports whether the connection closed, once everything agy sent before is handled.
func (p *Process) outputEnded() bool {
	select {
	case <-p.conn.Done():
		p.handleRest()
		return true
	default:
		return false
	}
}

// restWait bounds how long piko goes on handling what agy sent once agy exited. The connection never gets to the end of it when it closes over too many updates at once.
const restWait = time.Second

// handleRest returns once piko handled everything agy sent, which it can still be at as it sees agy exit.
func (p *Process) handleRest() {
	select {
	case <-p.client.ended:
		return
	case <-p.exited:
	}
	select {
	case <-p.client.ended:
	case <-time.After(restWait):
	}
}

// answered records agy's answer to a prompt of the turn, or why piko stopped waiting for one, under the lock Steer adds one after it with, then goes on to the steers that waited for it. It runs again once the prompt's request returns, which changes nothing by then unless the request was given up or agy wrote its ID another way.
func (p *Process) answered(t *turn, sent *sentPrompt, resp acp.PromptResponse, err error) {
	p.mu.Lock()
	if !sent.waits() {
		p.mu.Unlock()
		return
	}
	at, before := slices.Index(t.prompts, sent), t.reached()
	sent.resp, sent.err = resp, err
	sent.refused = at > before && (err != nil || resp.StopReason == acp.StopReasonCancelled)
	close(sent.done)
	// A turn given up over a failure still ends with it, though agy answers the prompts left with no error once it's cancelled.
	if now := t.reached(); err == nil && t.ctx.Err() == nil && now > at && now > before {
		t.replies.drop()
	}
	p.mu.Unlock()
	// Only here, where agy's next update waits for it. On another goroutine, that update could come first.
	p.moveOn(t)
}

func (p *Process) steered(t *turn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(t.prompts) > 1
}

// ImageUnreadable stands in for an image agy wouldn't take.
const ImageUnreadable = "[An image was left out here: it's damaged, or isn't a PNG, JPEG, GIF or WebP.]"

// ImageType is the MIME type an image's data has, or false when it can't be decoded, as agy decodes each image of a prompt and refuses the whole prompt over a damaged or mislabelled one. agy passes on an animated WebP unchecked, and the model's API refuses a damaged one.
func ImageType(data []byte) (string, bool) {
	if frame, animated := webpFrame(data); animated {
		data = frame
	}
	_, format, err := image.Decode(bytes.NewReader(data))
	return "image/" + format, err == nil
}

// readableImages is prompt with each image under the type its data has, or a note in place of one agy wouldn't take, which would fail every later turn too once piko replays it from history.
func readableImages(prompt []acp.ContentBlock) []acp.ContentBlock {
	readable := slices.Clone(prompt)
	for i, block := range prompt {
		if block.Image == nil {
			continue
		}
		readable[i] = acp.TextBlock(ImageUnreadable)
		if data, err := base64.StdEncoding.DecodeString(block.Image.Data); err == nil {
			if mime, ok := ImageType(data); ok {
				readable[i] = acp.ImageBlock(block.Image.Data, mime)
			}
		}
	}
	return readable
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

// await is the turn's result, once the request of each of its prompts returned or agy exited.
func (p *Process) await(id string, t *turn) (acp.PromptResponse, error) {
	for returned := 1; ; returned++ {
		exited := false
		select {
		case <-t.returned:
		case <-p.exited:
			exited = true
			p.handleRest()
		}
		if p.returnedAll(id, t, returned) || exited {
			return p.result(t)
		}
	}
}

// returnedAll reports whether the request of every prompt sent to the turn returned, which ends it, so no later steer joins it.
func (p *Process) returnedAll(id string, t *turn, returned int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if returned < len(t.prompts) {
		return false
	}
	p.endTurnLocked(id, t)
	return true
}

// result is agy's answer to the last prompt it took, with the usage of them all, or only that usage when agy left that prompt unanswered.
func (p *Process) result(t *turn) (acp.PromptResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var usage *acp.Usage
	for _, sent := range t.prompts {
		usage = addUsage(usage, sent.resp.Usage)
	}
	last := t.prompts[t.reached()]
	if last.waits() {
		return acp.PromptResponse{Usage: usage}, nil
	}
	resp := last.resp
	resp.Usage = usage
	return resp, last.err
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
	// asking is held from before a prompt is sent until its request is written, which asked gets the ID of first.
	asking sync.Mutex
	asked  func(id string)
}

func (i *input) Write(b []byte) (int, error) {
	if id := promptID(b); id != "" {
		i.asked(id)
	}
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
