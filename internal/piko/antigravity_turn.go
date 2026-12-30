package piko

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/inference"

	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/internal/bridgetool"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const antigravityToolInstructions = "piko's tools are functions named " + antigravity.ToolPrefix + "<tool name>. When piko's instructions refer to a tool by its short name, call the matching " + antigravity.ToolPrefix + " function with its advertised arguments."

// errAntigravityToolEnded cuts a turn one of its tool calls ended, as one that asks the user something does.
var errAntigravityToolEnded = errors.New("a tool call ended the turn")

// errAntigravityStepLimit cuts a turn whose replies went past the session's step limit.
var errAntigravityStepLimit = errors.New("Antigravity went past the step limit")

// antigravityClaimWait is how long a tool call waits for agy to announce it, which comes on another connection.
const antigravityClaimWait = 2 * time.Second

// antigravityExactWait is how long a call waits for the announcement matching its arguments before matching one by name alone.
const antigravityExactWait = 500 * time.Millisecond

// antigravityToolWithdrawWait is how long a turn waits for piko tool calls it withdrew to stop.
const antigravityToolWithdrawWait = 10 * time.Second

// antigravitySettleTimeout bounds checkpointing a turn, so a stuck agy can't hold the session.
const antigravitySettleTimeout = 30 * time.Second

func (a *Agent) runAntigravityTurn(ctx context.Context, prompt string, pastes []pasteRecord, emit turnEmitter, images []modelimage.Attachment) (string, error) {
	a.promptDropped = prompt != "" || len(images) > 0
	defer a.engine.ResetSkillAllowedTools()
	// An agent below the session, a subagent kept for follow-ups or a permission reviewer, stops its agy between turns rather than idling with the session; its next turn resumes the conversation.
	if a.depth > 0 {
		defer a.stopAntigravity()
	}
	if err := a.requireAntigravityRequest(ctx); err != nil {
		a.discardUnpreparedPrompt(prompt)
		return "", err
	}
	ctx, work := a.withTurnWork(ctx)
	a.iterations = work.stepCount()
	a.stopHookActive = false
	a.consecStopBlocks = 0
	a.turnHitLimit = false
	a.reviewDenials.reset()
	a.wake()
	if a.parentRoot != nil {
		if note, started := a.connectOwnMCP(ctx); started && note != "" {
			emit.notice(note)
		}
	}
	a.waitMCPReady(ctx)
	if a.parentRoot != nil {
		a.rebuildTools()
	}
	delivered := a.deliverTurnNotices(emit)
	prepared, err := a.prepareTurnPrompt(ctx, prompt, pastes, images, emit)
	if err != nil {
		return "", err
	}
	a.nameSession(ctx, prepared.namingRequest())
	defer func() {
		if prepared.skill && a.promptDropped {
			a.skillRuntime.RollbackActivation(prepared.activation.Marker)
		}
	}()
	if prepared.continuation && delivered == 0 && !resumedTurn(ctx) {
		return "", nil
	}
	a.seedAntigravityContextWindow()
	// A compacted history no longer starts with what agy holds, so the next exchange starts agy over from the summary.
	compaction := new(claudeCompaction)
	pendingTokens := int64(0)
	if !prepared.continuation {
		pendingTokens = estimateMessagesTokens([]parallelworks.ChatMessage{prepared.message})
	}
	if _, err := compaction.beforeInput(ctx, a, &prepared, pendingTokens, false, emit); err != nil {
		return "", err
	}
	var userMessage *parallelworks.ChatMessage
	if !prepared.continuation {
		if a.depth == 0 {
			a.checkpoints.startTurn(emit, prepared.rewindLabel(), prepared.rewindExpanded(), a.MessageCount(), messageId(prepared.message), a.skillRuntime.ActiveRecords(), a.retained.nextOrder(), prepared.typedRefs...)
		}
		userMessage = &prepared.message
		a.namePlanFile(ctx, displayText(prompt, pastes))
	}
	var output strings.Builder
	for exchange := 0; ; exchange++ {
		if reason := a.stopAtTokenBudget(work, emit); reason != "" {
			return reason, ctx.Err()
		}
		// At the step limit the turn ends below without another request to refuse.
		if exchange > 0 && !work.finalizing() {
			if err := a.requireAntigravityRequest(ctx); err != nil {
				return output.String(), a.antigravityTurnFailure(ctx, err)
			}
		}
		if exchange > 0 {
			compaction.maybe(ctx, a, 0, false, emit)
		}
		// agy can't be kept from calling tools, so unlike the native loop it isn't asked for a final summary.
		if work.finalizing() {
			a.turnHitLimit = true
			emit.notice("\n*" + stepLimitFallback(a.maxTurns) + "*\n")
			return output.String(), nil
		}
		text, again, ended, err := a.runAntigravityExchange(ctx, work, userMessage, emit)
		a.iterations = work.stepCount()
		output.WriteString(text)
		if err != nil {
			return output.String(), a.antigravityTurnFailure(ctx, err)
		}
		if reason := a.stopAtTokenBudget(work, emit); reason != "" {
			if a.endsOnReply() {
				return output.String(), nil
			}
			return reason, nil
		}
		userMessage = nil
		// A turn a call or hook ended ends there, as the native loop's does, without a Stop hook taking it up again; one at the step limit ends without the todo nudge.
		if again || !ended && (a.continueAfterStopHook(ctx, emit, text) || !work.finalizing() && a.nudgeOpenTodos()) {
			continue
		}
		return output.String(), nil
	}
}

// requireAntigravityRequest is requireAntigravity for the session's next request, stopping the agy an earlier one left running when it refuses.
func (a *Agent) requireAntigravityRequest(ctx context.Context) error {
	err := requireAntigravity(ctx, a.currentClient())
	if err != nil && ctx.Err() == nil {
		a.stopAntigravity()
	}
	return err
}

// antigravityTurnFailure is the error a turn that failed with err ends with.
func (a *Agent) antigravityTurnFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		// Not agy's error for the request it cut, nor the cause, which would hide a subagent's stall.
		return ctx.Err()
	}
	if errors.Is(err, antigravity.ErrSignInRequired) {
		// agy takes the login of a sign-in since only as it starts.
		a.stopAntigravity()
	}
	a.fireStopFailure(err)
	return err
}

// runAntigravityExchange runs one prompt in agy, in the conversation holding the most of pw's history, after what it hasn't seen. again asks for another exchange, for messages the user sent to replace the reply; ended reports a call or hook that ended the turn.
func (a *Agent) runAntigravityExchange(ctx context.Context, work *turnWork, userMessage *parallelworks.ChatMessage, emit turnEmitter) (string, bool, bool, error) {
	rt, err := a.antigravityRuntime(ctx)
	if err != nil {
		return "", false, false, err
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	tools := a.antigravityTools(rt)
	systemPrompt := a.externalSystemPrompt(ctx)
	if len(tools) > 0 {
		systemPrompt += "\n\n" + antigravityToolInstructions
	}
	if err := rt.ensure(ctx, a.AntigravityAccount(), tools, systemPrompt); err != nil {
		return "", false, false, err
	}
	id, missing, err := rt.sync(ctx, nonSystemMessages(a.snapshotMessages()), systemPrompt)
	if err != nil {
		return "", false, false, err
	}
	if err := a.applyAntigravityOptions(ctx, rt, id); err != nil {
		return "", false, false, err
	}
	mode := ""
	if a.fixedSystemPrompt == "" {
		mode = a.modeInstructions(antigravity.FunctionName("ExitPlanMode"))
	}
	blocks, err := antigravityPrompt(missing, userMessage, mode, rt.state.Live.Mode, rt.process.Images, rt.state.Refused)
	if err != nil {
		return "", false, false, err
	}

	runCtx, cutRun := context.WithCancelCause(ctx)
	defer cutRun(nil)
	// piko's tool calls run apart from the reply, so send now cutting the reply leaves a running call to its own send now handling.
	toolCtx, withdrawTools := context.WithCancelCause(ctx)
	defer withdrawTools(nil)
	turn := &antigravityTurn{a: a, rt: rt, process: rt.process, conversation: id, ctx: runCtx, toolCtx: toolCtx, cut: cutRun, withdraw: withdrawTools, work: work, emit: emit, model: a.Model(),
		showTask: a.parentRoot != nil || !a.hasSubagentEventSurface(), sequence: newClaudeCallOrder(), changed: make(chan struct{}), calls: map[string]*antigravityCall{}, unread: antigravityPromptImages(blocks)}
	if userMessage != nil {
		a.keepPrompt(*userMessage, emit)
	}
	a.recordProjectInstructions()
	if !turn.park() {
		// Send now came before agy started, so the user's messages go with the next prompt instead.
		a.deliverBetweenRequests(a.takePendingNotes(), emit)
		return "", true, false, nil
	}
	rt.turn.Store(turn)
	defer rt.turn.Store(nil)
	a.setInFlight(turn)
	defer a.setInFlight(nil)
	rt.state.Live.Mode = mode
	// On disk before agy reads the prompt, so after a daemon that died during the turn the next one doesn't take the conversation for one holding only the history before it.
	rt.state.Live.Digest = ""
	_ = rt.save()

	resp, err := rt.process.Prompt(runCtx, id, blocks, turn.update)
	turn.closeUpdates()
	// A PostToolBatch hook agy didn't wait for can still end the turn.
	turn.late.Wait()
	cause := context.Cause(runCtx)
	turn.stopParking()
	withdrawTools(turnstop.ErrCallWithdrawn)
	turn.waitTools(antigravityToolWithdrawWait)
	toolEnded := errors.Is(cause, errAntigravityToolEnded) && ctx.Err() == nil
	sentNow := errors.Is(cause, errSentNow) && ctx.Err() == nil
	stepLimit := errors.Is(cause, errAntigravityStepLimit) && ctx.Err() == nil
	cut := toolEnded || sentNow || stepLimit
	if cut {
		err = nil
	}
	if err == nil && !cut && resp.StopReason == acp.StopReasonCancelled {
		err = errors.New("Antigravity cancelled the turn on its own")
	}
	turn.finish(err != nil && ctx.Err() == nil)
	work.updateInflight(0, 0)
	// agy's usage sums every request of its turn, so the context the conversation takes comes from its usage updates.
	recorder := a.usageRecorder(ctx, "conversation")
	recorder.preserveLive = true
	usage, estimated := turn.usage(resp.Usage, err != nil || cut)
	recorder.estimated = estimated
	// With a cut's cause, a reply cut before it began, which agy reports nothing of, records nothing.
	recorder.record(turn.model, inference.Result{Content: turn.output.String(), Usage: usage, Err: cmp.Or(err, cause)}, nil, nil)
	window, live := turn.reportedContext()
	if !live {
		a.usage.SetLiveContextEstimate(a.liveContextEstimate(systemPrompt))
	}
	_ = antigravity.RecordContextWindow(antigravityModelID(turn.model), window)
	rt.state.Refused = turn.refusedImages(rt.state.Refused, err)
	clean := err == nil && !cut && resp.StopReason == acp.StopReasonEndTurn
	history := nonSystemMessages(a.snapshotMessages())
	digests := antigravityDigests(history)
	settleCtx, cancelSettle := context.WithTimeout(context.WithoutCancel(ctx), antigravitySettleTimeout)
	_ = rt.settle(settleCtx, digests[len(digests)-1], clean)
	cancelSettle()
	switch resp.StopReason {
	case acp.StopReasonMaxTokens:
		emit.notice("\n*Antigravity stopped the reply at the model's output limit.*\n")
	case acp.StopReasonRefusal:
		emit.notice("\n*The model declined to continue.*\n")
	case acp.StopReasonMaxTurnRequests:
		emit.notice("\n*Antigravity stopped the turn at its request limit.*\n")
	}
	// Past the step limit, the next exchange is the one that reports it.
	again := stepLimit
	// After settling, as the reminders below, so agy reads what a steer didn't reach it with in its next prompt.
	if unsteered := append(turn.takeUnread(clean), turn.takeUnsteered()...); len(unsteered) > 0 {
		a.handOver(unsteered)
		again = again || !toolEnded
	}
	if sentNow {
		if notes := a.takePendingNotes(); len(notes) > 0 {
			a.deliverBetweenRequests(notes, emit)
		}
		again = true
	}
	// After settling, so the conversation agy holds leaves out what it hasn't read, which it then reads with a prompt of its own.
	if reminders := turn.takeUnseen(); len(reminders) > 0 {
		for _, reminder := range reminders {
			a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(reminder)})
		}
		again = again || !toolEnded
	}
	return turn.output.String(), again, toolEnded, err
}

func nonSystemMessages(messages []parallelworks.ChatMessage) []parallelworks.ChatMessage {
	return slices.DeleteFunc(messages, func(m parallelworks.ChatMessage) bool { return m.Role == "system" })
}

// applyAntigravityOptions sets the conversation's model and thinking level to the session's.
func (a *Agent) applyAntigravityOptions(ctx context.Context, rt *antigravityRuntime, id string) error {
	options := rt.open[id]
	var err error
	if model := antigravityModelID(a.Model()); model != options.Model {
		if !options.Offers(antigravity.OptionModel, model) {
			return errAntigravityModelNotOffered(model)
		}
		if options, err = rt.process.Set(ctx, id, antigravity.OptionModel, model); err != nil {
			return err
		}
		rt.open[id] = options
	}
	offered := make([]string, 0, len(options.Efforts))
	for _, choice := range options.Efforts {
		offered = append(offered, choice.Value)
	}
	antigravityModels.forAccount(rt.account).learnEfforts(a.Model(), offered)
	if effort := serverapi.ModelEffort(a.turnEffort(), offered); effort != "" && effort != options.Effort && options.Offers(antigravity.OptionEffort, effort) {
		if options, err = rt.process.Set(ctx, id, antigravity.OptionEffort, effort); err != nil {
			return err
		}
		rt.open[id] = options
	}
	return nil
}

// antigravityPrompt is what agy reads next: the mode when it changed, the messages it missed without the images refused names, and the user's message.
func antigravityPrompt(missing []parallelworks.ChatMessage, userMessage *parallelworks.ChatMessage, mode, read string, images bool, refused []string) ([]acp.ContentBlock, error) {
	var blocks []acp.ContentBlock
	if mode != "" && mode != read {
		blocks = append(blocks, acp.TextBlock(systemReminder(mode)))
	}
	onlyUser := !slices.ContainsFunc(missing, func(m parallelworks.ChatMessage) bool { return m.Role != "user" })
	if onlyUser {
		// Direction and reminders pw added since agy's last reply read as they would have.
		for _, message := range missing {
			content, err := antigravityContent(message.Content, images)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, content...)
		}
	} else {
		blocks = append(blocks, antigravityMissed(missing, images)...)
	}
	blocks = withoutRefusedImages(blocks, refused)
	if userMessage != nil {
		content, err := antigravityContent(userMessage.Content, images)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, content...)
	}
	if len(blocks) == 0 {
		blocks = append(blocks, acp.TextBlock(systemReminder("Continue the existing task.")))
	}
	return blocks, nil
}

// antigravityTools are the session's tools as agy calls them, each running in whichever turn agy calls it during.
func (a *Agent) antigravityTools(rt *antigravityRuntime) []bridgetool.Tool {
	if a.ToolsEffectivelyDisabled() {
		return nil
	}
	registry := a.currentTools()
	visible := registry.visible()
	slices.SortFunc(visible, func(x, y ToolImpl) int { return strings.Compare(x.Name(), y.Name()) })
	tools := make([]bridgetool.Tool, 0, len(visible))
	for _, tool := range visible {
		name := tool.Name()
		tools = append(tools, bridgetool.Tool{Name: name, Description: tool.Description(), Parameters: tool.Parameters(), ReadOnly: registry.overlapsSometimes(name),
			Execute: func(_ context.Context, request bridgetool.Request) (bridgetool.Result, error) {
				turn := rt.turn.Load()
				if turn == nil {
					return bridgetool.Result{}, errors.New("Antigravity called a piko tool outside a turn")
				}
				return turn.execute(name, request.Input), nil
			}})
	}
	return tools
}

// antigravityTurn is one prompt agy runs: what it says and calls, which pw records as it goes.
type antigravityTurn struct {
	a  *Agent
	rt *antigravityRuntime
	// process and conversation are the agy and session the turn runs in, which a steer joins.
	process      *antigravity.Process
	conversation string
	ctx          context.Context
	// toolCtx is the context piko's tool calls run on, which outlasts a cut reply.
	toolCtx  context.Context
	cut      context.CancelCauseFunc
	withdraw context.CancelCauseFunc
	work     *turnWork
	emit     turnEmitter
	model    string
	showTask bool
	// sequence holds a call that can't overlap others until the calls that arrived before it end, as agy runs calls it reads as read-only side by side.
	sequence *claudeCallOrder

	// parkMu guards how send now cuts the reply, which only a reply with no piko tool call running parks.
	parkMu   sync.Mutex
	unparkFn func()
	running  int
	idle     chan struct{}
	stopped  bool

	// late runs PostToolBatch for a reply whose last piko call agy answered itself, apart from agy's updates, which mustn't wait on it. It also counts the handovers readQueued has under way, which agy exiting doesn't end.
	late sync.WaitGroup

	mu      sync.Mutex
	changed chan struct{}
	calls   map[string]*antigravityCall
	order   []*antigravityCall
	replies []*antigravityReply
	output  strings.Builder
	warned  map[string]bool
	// window is the model's context window, 0 until agy names it.
	window int64
	// live reports agy telling how much of the context the conversation takes.
	live bool
	// spent is the turn's tokens so far, for its budget: agy totals them only at the turn's end, but reports the context each request took, its reply included, once the request ends, a stopped one's too unless the model hadn't written anything.
	spent int64
	// unread names the images sent since the last request the model took, any of which it may refuse the next one over, and read those of the requests it took.
	unread, read []string
	// unseen is what PostToolBatch hooks added once agy already had every result of their reply, and a note of images it refused by then, which it reads with its next prompt.
	unseen []string
	// over marks a turn whose prompt returned. An agy that exited can leave updates the connection still hands over, which no longer count.
	over bool
	// unsteered is what a steer that didn't reach agy took, which goes with the next steer, or which the conversation records once the turn settles.
	unsteered []handover
	// queued are the steers agy didn't take at once.
	queued []*antigravityQueuedSteer
}

// antigravityQueuedSteer is a steer agy holds until the reply it's making ends, which it reads only then.
type antigravityQueuedSteer struct {
	handovers []handover
	// images marks a steer with images the reply's calls returned.
	images bool
	read   bool
}

// takeUnread is what agy never read of the steers it queued, as in a turn stopped before agy went on to them. A turn that ended cleanly passes none of its messages on again, so agy hears of the images it never got.
func (t *antigravityTurn) takeUnread(clean bool) []handover {
	t.mu.Lock()
	defer t.mu.Unlock()
	var unread []handover
	for _, steer := range t.queued {
		if steer.read {
			continue
		}
		unread = append(unread, steer.handovers...)
		if clean && steer.images {
			t.unseen = append(t.unseen, antigravityImagesUnseen)
		}
	}
	t.queued = nil
	return unread
}

func (t *antigravityTurn) takeUnsteered() []handover {
	t.mu.Lock()
	defer t.mu.Unlock()
	unsteered := t.unsteered
	t.unsteered = nil
	return unsteered
}

// closeUpdates ends what agy's updates can change, before the turn records what they left.
func (t *antigravityTurn) closeUpdates() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.over = true
}

func (t *antigravityTurn) updatesClosed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.over
}

func (t *antigravityTurn) reportedContext() (window int64, live bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.window, t.live
}

type antigravityCall struct {
	id, name, args string
	// foreign marks a tool of agy's own, which pw doesn't run.
	foreign  bool
	claimed  bool
	outcome  *toolCallOutcome
	recorded bool
	// batched marks a call PostToolBatch has had.
	batched bool
	reply   *antigravityReply
}

// antigravityReply is one assistant message, which the conversation records with the first result of its calls.
type antigravityReply struct {
	text     strings.Builder
	calls    []*antigravityCall
	appended bool
	results  int
	// reminders are what PostToolBatch hooks added, which the conversation records after the reply's results.
	reminders []string
	// todo is the TodoWrite nudge sent with the reply's last result, which the conversation records after its reminders.
	todo string
	// handovers are what a steer handed agy after the reply's calls, which the conversation records last, as agy read them.
	handovers []handover
}

// antigravityFinished is a call of a finished batch, with its outcome.
type antigravityFinished struct {
	id, name, args string
	outcome        toolCallOutcome
}

func (t *antigravityTurn) shows(name string) bool { return t.showTask || name != "Task" }

// park lets send now cut the reply; false when send now already waits, so the reply mustn't start.
func (t *antigravityTurn) park() bool {
	t.parkMu.Lock()
	defer t.parkMu.Unlock()
	return t.parkLocked()
}

func (t *antigravityTurn) parkLocked() bool {
	unpark, asked := t.a.parkSendNow(func() { t.cut(errSentNow) })
	if asked {
		t.cut(errSentNow)
		return false
	}
	t.unparkFn = unpark
	return true
}

// stopParking ends send now's hold on the reply once agy has answered.
func (t *antigravityTurn) stopParking() {
	t.parkMu.Lock()
	defer t.parkMu.Unlock()
	t.stopped = true
	if t.unparkFn != nil {
		t.unparkFn()
		t.unparkFn = nil
	}
}

// toolStarted counts a call running; false once agy has answered, when no call of its reply can still run.
func (t *antigravityTurn) toolStarted() bool {
	t.parkMu.Lock()
	defer t.parkMu.Unlock()
	if t.stopped {
		return false
	}
	t.running++
	if t.running == 1 {
		t.idle = make(chan struct{})
		if t.unparkFn != nil {
			t.unparkFn()
			t.unparkFn = nil
		}
	}
	return true
}

// toolEnded parks send now's cut of the reply again once no call runs, which cuts it at once if send now came meanwhile.
func (t *antigravityTurn) toolEnded() {
	t.parkMu.Lock()
	defer t.parkMu.Unlock()
	t.running--
	if t.running == 0 {
		close(t.idle)
		if !t.stopped && t.ctx.Err() == nil {
			t.parkLocked()
		}
	}
}

func (t *antigravityTurn) waitTools(limit time.Duration) {
	t.parkMu.Lock()
	running, idle := t.running, t.idle
	t.parkMu.Unlock()
	if running == 0 {
		return
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-idle:
	case <-timer.C:
	}
}

func (t *antigravityTurn) signalLocked() {
	close(t.changed)
	t.changed = make(chan struct{})
}

// openReplyLocked is the reply new text and calls join, starting one after a reply the conversation recorded.
func (t *antigravityTurn) openReplyLocked() *antigravityReply {
	if n := len(t.replies); n > 0 && !t.replies[n-1].appended {
		return t.replies[n-1]
	}
	reply := &antigravityReply{}
	t.replies = append(t.replies, reply)
	if _, over := t.work.nextStep(); over {
		t.cut(errAntigravityStepLimit)
	}
	return reply
}

// usage is what agy reported the turn took, or what its requests add up to for a turn that ended unfinished when agy reported less, as one that exited does.
func (t *antigravityTurn) usage(reported *acp.Usage, unfinished bool) (usage *parallelworks.Usage, estimated bool) {
	usage = antigravityUsage(reported)
	t.mu.Lock()
	defer t.mu.Unlock()
	if !unfinished || t.spent == 0 || usage != nil && usage.TotalTokens >= t.spent {
		return usage, false
	}
	return &parallelworks.Usage{PromptTokens: t.spent, TotalTokens: t.spent}, true
}

func (t *antigravityTurn) update(u acp.SessionUpdate) {
	if t.updatesClosed() {
		return
	}
	// Once a call or hook ended the turn, or it went past the step limit, nothing agy says or calls before it takes the cancel in counts.
	if t.refuses() && (u.AgentMessageChunk != nil || u.AgentThoughtChunk != nil || u.ToolCall != nil) {
		return
	}
	// Nor does what it says once the turn was stopped, such as that it made a write the stop kept from running. A call it makes is still recorded, as agy runs its own tools itself.
	if t.toolCtx.Err() != nil && (u.AgentMessageChunk != nil || u.AgentThoughtChunk != nil) {
		return
	}
	switch {
	case u.AgentMessageChunk != nil:
		if text := u.AgentMessageChunk.Content.Text; text != nil && text.Text != "" {
			t.mu.Lock()
			reply := t.openReplyLocked()
			// The text that opens the reply past the step limit is cut with it.
			if t.refuses() {
				t.mu.Unlock()
				return
			}
			reply.text.WriteString(text.Text)
			t.output.WriteString(text.Text)
			t.mu.Unlock()
			t.emit.chunk(text.Text)
		}
	case u.AgentThoughtChunk != nil:
		if text := u.AgentThoughtChunk.Content.Text; text != nil && text.Text != "" {
			t.emit.reasoning(text.Text)
		}
	case u.ToolCall != nil:
		function := u.ToolCall.Title
		if u.ToolCall.Name != nil {
			function = *u.ToolCall.Name
		}
		id := string(u.ToolCall.ToolCallId)
		t.declare(id, function, u.ToolCall.RawInput)
		if status := u.ToolCall.Status; status == acp.ToolCallStatusCompleted || status == acp.ToolCallStatusFailed {
			t.result(id, status == acp.ToolCallStatusFailed, antigravityToolText(u.ToolCall.Content))
		}
	case u.ToolCallUpdate != nil:
		status, _ := u.ToolCallUpdate.Status.Value()
		if status == acp.ToolCallStatusCompleted || status == acp.ToolCallStatusFailed {
			content, _ := u.ToolCallUpdate.Content.Value()
			t.result(string(u.ToolCallUpdate.ToolCallId), status == acp.ToolCallStatusFailed, antigravityToolText(content))
		}
	case u.UsageUpdate != nil:
		window, used := u.UsageUpdate.Size, u.UsageUpdate.Used
		t.a.setAntigravityContextWindow(t.model, window)
		if used > 0 {
			t.a.usage.SetLiveContext(used, false)
		}
		t.mu.Lock()
		t.window, t.live = cmp.Or(window, t.window), t.live || used > 0
		t.spent += used
		if used > 0 {
			t.read, t.unread = append(t.read, t.unread...), nil
		}
		if !t.over {
			t.work.updateInflight(t.spent, 0)
		}
		t.mu.Unlock()
	}
}

// antigravityToolText is a tool result's text as agy reported it.
func antigravityToolText(content []acp.ToolCallContent) string {
	var parts []string
	for _, item := range content {
		if item.Content != nil && item.Content.Content.Text != nil {
			parts = append(parts, item.Content.Content.Text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// antigravityArgs are a call's arguments without the summary agy adds to its own record of them.
func antigravityArgs(raw json.RawMessage) string {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil || args == nil {
		return "{}"
	}
	delete(args, "toolSummary")
	data, err := json.Marshal(args)
	if err != nil {
		return "{}"
	}
	return string(data)
}

func (t *antigravityTurn) declare(id, function string, raw json.RawMessage) {
	name, ok := "", false
	if t.rt.tools != nil {
		name, ok = t.rt.tools.Tool(function)
	}
	if !ok {
		name = function
	}
	args := antigravityArgs(raw)
	t.mu.Lock()
	if _, seen := t.calls[id]; seen || id == "" {
		t.mu.Unlock()
		return
	}
	reply := t.openReplyLocked()
	// A call that opens the reply past the step limit is cut with it, as its text is.
	if t.refuses() {
		t.mu.Unlock()
		return
	}
	warn := !ok && !antigravityPlumbing[name] && !t.warned[name]
	if warn {
		if t.warned == nil {
			t.warned = map[string]bool{}
		}
		t.warned[name] = true
	}
	call := &antigravityCall{id: id, name: name, args: args, foreign: !ok, reply: reply}
	reply.calls = append(reply.calls, call)
	t.calls[id] = call
	t.order = append(t.order, call)
	t.signalLocked()
	t.mu.Unlock()
	if warn {
		t.emit.warning("Antigravity ran its own tool " + name + ", which piko's permissions don't check.")
	}
	if t.shows(name) {
		t.emit.toolStartInReply(name, args, id)
	}
}

// antigravityPlumbing are agy's own tools that reach no file, command or network: its MCP lookup, which reaches only piko's server, and its background tasks, which nothing starts.
var antigravityPlumbing = map[string]bool{"call_mcp_tool": true, "list_resources": true, "read_resource": true, "manage_task": true}

// claim matches a call agy made to piko's server with the call it announced: by arguments, else, once no announcement matches them for a moment, by name when only one call of that name waits; nil when the turn ended before agy announced it. A call matched by name records the arguments it ran with.
func (t *antigravityTurn) claim(name string, input json.RawMessage) *antigravityCall {
	exact := time.NewTimer(antigravityExactWait)
	defer exact.Stop()
	deadline := time.NewTimer(antigravityClaimWait)
	defer deadline.Stop()
	byNameAllowed := false
	for {
		t.mu.Lock()
		var byName []*antigravityCall
		for _, call := range t.order {
			// A call agy already reported is one it answered without piko, never the one piko now runs.
			if call.claimed || call.foreign || call.recorded || call.name != name {
				continue
			}
			if bridgetool.InputsEqual(json.RawMessage(call.args), input) {
				call.claimed = true
				t.mu.Unlock()
				return call
			}
			byName = append(byName, call)
		}
		if byNameAllowed && len(byName) == 1 {
			call := byName[0]
			call.claimed = true
			call.args = string(input)
			t.mu.Unlock()
			return call
		}
		changed := t.changed
		t.mu.Unlock()
		select {
		case <-changed:
			continue
		case <-exact.C:
			byNameAllowed = true
			continue
		case <-deadline.C:
		case <-t.toolCtx.Done():
			// The turn ended before agy announced the call, which then never runs.
			return nil
		}
		// agy never announced it: the conversation still records the call it ran, unless it opened the reply past the step limit.
		id := "call_" + uuid.NewString()
		t.declare(id, antigravity.FunctionName(name), input)
		t.mu.Lock()
		call := t.calls[id]
		if call != nil {
			call.claimed = true
		}
		t.mu.Unlock()
		return call
	}
}

func (t *antigravityTurn) execute(name string, input json.RawMessage) bridgetool.Result {
	if !t.toolStarted() {
		return bridgetool.Result{Text: toolErrorText(t.toolCtx, name, errors.New("Antigravity's reply had already ended")), IsError: true}
	}
	defer t.toolEnded()
	if t.refuses() {
		return bridgetool.Result{Text: toolErrorText(t.toolCtx, name, context.Cause(t.ctx)), IsError: true}
	}
	if len(input) == 0 || string(input) == "null" {
		input = json.RawMessage(`{}`)
	}
	call := t.claim(name, input)
	if call == nil {
		// Withdrawn before agy announced it, or past the step limit, which cuts the reply without withdrawing its calls yet.
		cause := context.Cause(t.toolCtx)
		if cause == nil {
			cause = context.Cause(t.ctx)
		}
		return bridgetool.Result{Text: toolErrorText(t.toolCtx, name, cause), IsError: true}
	}
	tc := parallelworks.ToolCall{ID: new(call.id), Type: new("function"), Function: parallelworks.FunctionCall{Name: name, Arguments: string(input)}}
	var outcome toolCallOutcome
	switch {
	case t.toolCtx.Err() != nil:
		outcome = toolCallOutcome{text: toolErrorText(t.toolCtx, name, context.Cause(t.toolCtx)), isError: true}
	// A call agy never announced opens its reply as piko claims it, which can take the turn past the step limit.
	case t.refuses():
		outcome = toolCallOutcome{text: toolErrorText(t.toolCtx, name, context.Cause(t.ctx)), isError: true}
	case name == "Task":
		outcome = t.a.executeTaskCall(withSendNowSlot(t.toolCtx, t.a), tc)
	default:
		if waited := t.sequence.wait(t.toolCtx, call.id, t.a.currentTools().concurrentCall(name, input)); waited != nil {
			outcome = toolCallOutcome{text: toolErrorText(t.toolCtx, name, waited), isError: true}
		} else {
			outcome = t.a.executeRecovered(withSendNowSlot(t.toolCtx, t.a), tc)
		}
		t.sequence.finish(call.id)
	}
	t.mu.Lock()
	call.outcome = &outcome
	batch := t.finishedBatchLocked(call.reply)
	t.mu.Unlock()
	// agy reads the images its reply's calls returned from the steer that ends the batch.
	images := outcome.images
	if len(images) > 0 && t.process.Images {
		images = nil
	}
	// Before agy has the result, so the calls alongside are withdrawn and later ones refused.
	var reminders []string
	if stopsAntigravityTurn(name, outcome) {
		t.stop()
	} else if len(batch) > 0 {
		var unshown []modelimage.Attachment
		reminders, unshown = t.finishBatch(call.reply, batch)
		images = append(images, unshown...)
	}
	result := bridgetool.Result{Text: outcome.text, IsError: outcome.isError}
	for _, reminder := range reminders {
		result.Text += "\n\n" + systemReminder(reminder)
	}
	room := antigravityResultImageBytes
	for i, image := range images {
		mime, ok := antigravity.ImageType(image.Data)
		if !ok {
			result.Text += "\n\n" + antigravity.ImageUnreadable
			continue
		}
		if room -= len(image.Data); room < 0 {
			result.Text += fmt.Sprintf("\n\n[Images left out, as Antigravity takes no more in one result: %d]", len(images)-i)
			break
		}
		t.sending(antigravityImageDigest(image.Data))
		result.Images = append(result.Images, bridgetool.Image{Data: image.Data, MIME: mime})
	}
	return result
}

// antigravityResultImageBytes keeps a tool result, whose images MCP carries as base64, under the 16 MiB past which agy fails the whole call.
const antigravityResultImageBytes = 11 << 20

// runsLocked reports a piko call of the reply still to finish; the turn's mu is held.
func (r *antigravityReply) runsLocked() bool {
	return slices.ContainsFunc(r.calls, func(c *antigravityCall) bool { return !c.foreign && c.outcome == nil && !c.recorded })
}

// finishedBatchLocked is the reply's piko calls PostToolBatch hasn't had, once none of its calls still runs; nil before then.
func (t *antigravityTurn) finishedBatchLocked(reply *antigravityReply) []antigravityFinished {
	if reply.runsLocked() {
		return nil
	}
	var batch []antigravityFinished
	for _, call := range reply.calls {
		if call.foreign || call.batched || call.outcome == nil {
			continue
		}
		call.batched = true
		batch = append(batch, antigravityFinished{id: call.id, name: call.name, args: call.args, outcome: *call.outcome})
	}
	return batch
}

// finishBatch ends a reply's calls as finishToolBatch ends a batch, while agy still waits for the last result: a hook that ended the turn ends it, else PostToolBatch hooks run, the TodoWrite nudge follows when one is due, and the images the calls returned and what arrived meanwhile steer agy. It returns the context they added and the images the steer didn't reach agy with, which the last result carries.
func (t *antigravityTurn) finishBatch(reply *antigravityReply, batch []antigravityFinished) ([]string, []modelimage.Attachment) {
	for _, notice := range t.a.drainHookNotices() {
		t.emit.notice("\n*" + notice + "*\n")
	}
	if t.endsAtBatch(batch) {
		return nil, nil
	}
	reminders := t.postToolBatch(batch)
	if t.work.exhausted(t.emit) != "" {
		t.stop()
	}
	todo := ""
	if !t.refuses() {
		// Counting the reply, which agy hasn't reported a result of yet, as the native loop counts the reply it just recorded.
		var pending []parallelworks.ChatMessage
		t.mu.Lock()
		if !reply.appended {
			pending = append(pending, t.replyMessageLocked(reply))
		}
		t.mu.Unlock()
		todo = t.a.todoReminder(pending...)
	}
	handovers, unshown, later := t.steer(batch)
	t.afterResults(reply, reminders, todo, handovers)
	reminders = slices.Clip(reminders)
	if todo != "" {
		reminders = append(reminders, todo)
	}
	if later {
		reminders = append(reminders, antigravityImagesLater)
	}
	return reminders, unshown
}

// batchImages are the images of a batch's results as agy reads them in a prompt, each call's after a note naming it, and the images alone. In a tool result agy shows the model only images of a few KB and turns a larger one into the path of a file.
func (t *antigravityTurn) batchImages(batch []antigravityFinished) ([]acp.ContentBlock, []modelimage.Attachment) {
	var blocks []acp.ContentBlock
	var images []modelimage.Attachment
	for _, call := range batch {
		if len(call.outcome.images) == 0 || !t.process.Images {
			continue
		}
		args := escapeMissedTags(textutil.TruncateBytes(call.args, 1<<10))
		blocks = append(blocks, acp.TextBlock(systemReminder("The images "+antigravity.FunctionName(call.name)+" returned for "+args+", in order:")))
		for _, image := range call.outcome.images {
			blocks = append(blocks, acp.ImageBlock(base64.StdEncoding.EncodeToString(image.Data), image.Mime))
		}
		images = append(images, call.outcome.images...)
	}
	return blocks, images
}

// antigravityImagesUnseen tells agy that images its calls returned never reached it.
const antigravityImagesUnseen = "The images your last tool calls returned couldn't be shown to you. Make the calls again if you still need to see them."

// antigravityImagesLater tells agy, with its calls' last result, that it queued the images they returned.
const antigravityImagesLater = "The images your last tool calls returned come in a message of their own. If you don't see it yet, you may only get it once you finish this reply."

// sendSteer steers agy with blocks, which toolImages says hold images its calls returned. When agy only queues them, the conversation records handovers once agy goes on to them, after the reply it finished without them.
func (t *antigravityTurn) sendSteer(blocks []acp.ContentBlock, handovers []handover, toolImages bool) (queued bool, err error) {
	images := antigravityPromptImages(blocks)
	t.sending(images...)
	steer := &antigravityQueuedSteer{handovers: handovers, images: toolImages}
	queued, err = t.process.Steer(t.ctx, t.conversation, blocks, func() { t.readQueued(steer, images) })
	if queued {
		t.mu.Lock()
		t.queued = append(t.queued, steer)
		t.mu.Unlock()
	}
	return queued, err
}

// readQueued records a queued steer's messages, and the images it holds, as agy goes on to it. Once the turn is over, takeUnread passes them on instead.
func (t *antigravityTurn) readQueued(steer *antigravityQueuedSteer, images []string) {
	t.mu.Lock()
	if t.over {
		t.mu.Unlock()
		return
	}
	// Under mu, so none starts once the turn waits for them.
	t.late.Add(1)
	defer t.late.Done()
	// Again, as the requests agy made since didn't hold them.
	t.unread = append(t.unread, images...)
	steer.read = true
	if len(steer.handovers) == 0 {
		t.mu.Unlock()
		return
	}
	// The calls that led to the steer are a reply's, so there is one.
	reply := t.replies[len(t.replies)-1]
	if reply.results < len(reply.calls) {
		reply.handovers = append(reply.handovers, steer.handovers...)
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()
	t.appendReply(reply)
	t.a.handOver(steer.handovers)
}

// steer hands agy the images the batch's calls returned and what arrived while the reply's calls ran, as the native loop hands it over after a batch, before agy has their last result: agy reads it as the user's message before its next step. Nothing is handed over in a turn that ended or that send now cuts, which hands it over with the next prompt. It returns what it handed over, which the conversation records after the reply's results, the images it couldn't show, and whether agy only queued images it reads later; what a steer didn't reach agy with waits for the next message to steer, or for the turn to settle.
func (t *antigravityTurn) steer(batch []antigravityFinished) (handed []handover, unshown []modelimage.Attachment, later bool) {
	if t.ctx.Err() != nil || t.toolCtx.Err() != nil || t.a.sendingNow() {
		return nil, nil, false
	}
	blocks, images := t.batchImages(batch)
	handovers := t.a.betweenRequests(t.a.takePendingNotes(), t.emit)
	if len(blocks) == 0 && len(handovers) == 0 {
		return nil, nil, false
	}
	queued := false
	var err error
	if len(handovers) > 0 {
		// What an earlier steer didn't reach agy with goes first, as it was sent first.
		handovers = append(t.takeUnsteered(), handovers...)
		// Refused, they wait for the turn's next request, which says why.
		err = requireAntigravityPolicy(t.ctx, t.a.currentClient())
	}
	if len(handovers) > 0 && err == nil {
		messages := make([]parallelworks.ChatMessage, 0, len(handovers))
		for _, h := range handovers {
			messages = append(messages, h.message)
		}
		var direction []acp.ContentBlock
		direction, err = antigravityPrompt(messages, nil, "", "", t.process.Images, nil)
		blocks = append(blocks, direction...)
	}
	if err == nil {
		queued, err = t.sendSteer(blocks, handovers, len(images) > 0)
	}
	if err != nil {
		t.mu.Lock()
		t.unsteered = append(t.unsteered, handovers...)
		t.mu.Unlock()
		return nil, images, false
	}
	if queued {
		return nil, nil, len(images) > 0
	}
	return handovers, nil, false
}

// afterResults keeps what the conversation records after the reply's results until agy reports the last of them: the context PostToolBatch hooks added and the TodoWrite nudge, which agy reads with that result, then what a steer handed it. When agy already reported it, as when the turn was stopped meanwhile, agy had the steer's handovers, which join the conversation at once, but never read the result the rest went with: the hooks' context waits for its next prompt, and the nudge, which the conversation then doesn't hold, is due again at the next batch.
func (t *antigravityTurn) afterResults(reply *antigravityReply, reminders []string, todo string, handovers []handover) {
	t.mu.Lock()
	if reply.results < len(reply.calls) {
		reply.reminders = append(reply.reminders, reminders...)
		reply.todo = todo
		reply.handovers = append(reply.handovers, handovers...)
		t.mu.Unlock()
		return
	}
	t.unseen = append(t.unseen, reminders...)
	t.mu.Unlock()
	t.a.handOver(handovers)
}

// postToolBatch runs PostToolBatch hooks on a finished batch, ending the turn when one ends it, and returns the context they added.
func (t *antigravityTurn) postToolBatch(batch []antigravityFinished) []string {
	if !t.a.hooks.HasHooks(hooks.PostToolBatch) {
		return nil
	}
	calls := make([]hooks.BatchToolCall, 0, len(batch))
	for _, call := range batch {
		calls = append(calls, hooks.BatchToolCall{ToolName: call.name, ToolUseID: call.id, IsError: call.outcome.isError})
	}
	out := t.a.dispatchHook(t.toolCtx, hooks.PostToolBatch, hooks.PostToolBatchInput(calls))
	emitHookNotices(out, t.emit.notice)
	if !out.Continue || out.Block {
		t.end(hooks.Reason(out, "Turn ended by PostToolBatch hook."))
		return nil
	}
	return out.AdditionalContext
}

// sending notes images about to reach agy.
func (t *antigravityTurn) sending(images ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.unread = append(t.unread, images...)
}

// refusedImages is refused, the images of requests the model refused, without those it took in this turn, and with those it hadn't when it refused the turn's request, as err says.
func (t *antigravityTurn) refusedImages(refused []string, err error) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	refused = slices.DeleteFunc(refused, func(image string) bool { return slices.Contains(t.read, image) })
	if _, ok := errors.AsType[*antigravity.RefusedError](err); !ok || isContextLengthError(err) {
		return refused
	}
	for _, image := range t.unread {
		if !slices.Contains(refused, image) {
			refused = append(refused, image)
		}
	}
	return refused
}

func (t *antigravityTurn) takeUnseen() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	unseen := t.unseen
	t.unseen = nil
	return unseen
}

// endsAtBatch reports a finished batch that leaves the turn ended or stopped, ending it when a hook ended it at one of the batch's calls.
func (t *antigravityTurn) endsAtBatch(batch []antigravityFinished) bool {
	if t.ctx.Err() != nil || t.toolCtx.Err() != nil {
		return true
	}
	for _, call := range batch {
		if stopsAntigravityTurn(call.name, call.outcome) {
			return true
		}
		if call.outcome.endTurn {
			t.end(cmp.Or(call.outcome.endReason, "Turn ended by hook."))
			return true
		}
	}
	return false
}

// end ends the turn for reason, which the user sees.
func (t *antigravityTurn) end(reason string) {
	t.emit.notice("\n*" + reason + "*\n")
	t.stop()
}

// stop ends the turn at a call: the calls still running are withdrawn, and nothing agy says or calls after counts.
func (t *antigravityTurn) stop() {
	t.withdraw(turnstop.ErrCallWithdrawn)
	t.cut(errAntigravityToolEnded)
}

// ended reports a turn a call or hook ended.
func (t *antigravityTurn) ended() bool {
	return errors.Is(context.Cause(t.ctx), errAntigravityToolEnded)
}

// refuses reports a turn that runs no more of agy's calls: one a call or hook ended, or one past the step limit.
func (t *antigravityTurn) refuses() bool {
	return t.ended() || errors.Is(context.Cause(t.ctx), errAntigravityStepLimit)
}

// result records a call's result once agy has it, after the reply that made the call.
func (t *antigravityTurn) result(id string, failed bool, reported string) {
	t.mu.Lock()
	call := t.calls[id]
	if call == nil || call.recorded {
		t.mu.Unlock()
		return
	}
	call.recorded = true
	outcome := toolCallOutcome{text: reported, isError: failed}
	var batch []antigravityFinished
	// answered reports agy answering the reply's last call itself, which finishBatch never sees.
	answered := false
	if call.outcome != nil {
		outcome = *call.outcome
	} else if !call.claimed {
		answered = !call.reply.runsLocked()
		if !call.foreign {
			batch = t.finishedBatchLocked(call.reply)
		}
	}
	t.mu.Unlock()
	t.appendReply(call.reply)
	t.recordResult(call, outcome)
	// A hook that ended the turn at this call ends it once the calls of its reply finish, in finishBatch, as the native loop ends a batch.
	if stopsAntigravityTurn(call.name, outcome) {
		t.stop()
	}
	// agy answered a piko call itself, finishing its reply's calls: a hook that ended the turn at one of them ends it, and the steer with the others' images and PostToolBatch run apart from agy's updates, which holding up would stall the connection.
	if len(batch) > 0 && !t.endsAtBatch(batch) && (t.a.hooks.HasHooks(hooks.PostToolBatch) || slices.ContainsFunc(batch, func(c antigravityFinished) bool { return len(c.outcome.images) > 0 })) {
		// Started under mu, so none starts once the turn waits for them.
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.over {
			return
		}
		t.late.Go(func() {
			var unseen []string
			// A cut turn's images reach agy with its next prompt, which passes on the messages of the turn.
			if blocks, _ := t.batchImages(batch); len(blocks) > 0 {
				if _, err := t.sendSteer(blocks, nil, true); err != nil && t.ctx.Err() == nil {
					unseen = append(unseen, antigravityImagesUnseen)
				}
			}
			if unseen = append(unseen, t.postToolBatch(batch)...); len(unseen) > 0 {
				t.mu.Lock()
				t.unseen = append(t.unseen, unseen...)
				t.mu.Unlock()
			}
			if t.work.exhausted(t.emit) != "" {
				t.stop()
			}
		})
	} else if answered && t.work.exhausted(t.emit) != "" {
		t.stop()
	}
}

// stopsAntigravityTurn reports a call the user stopped the turn at; a subagent's stop is its own, as in finishToolBatch.
func stopsAntigravityTurn(name string, outcome toolCallOutcome) bool {
	return name != "Task" && outcome.stopsTurn
}

// appendReply records reply in the conversation, once, after the results of earlier replies' calls, which must follow their own reply.
func (t *antigravityTurn) appendReply(reply *antigravityReply) {
	t.recordEarlierResults(reply)
	t.mu.Lock()
	if reply.appended {
		t.mu.Unlock()
		return
	}
	reply.appended = true
	text := reply.text.String()
	message := t.replyMessageLocked(reply)
	t.mu.Unlock()
	t.a.appendMessage(message)
	t.a.messageDisplayed(text)
}

// replyMessageLocked is reply as the conversation records it.
func (t *antigravityTurn) replyMessageLocked(reply *antigravityReply) parallelworks.ChatMessage {
	message := parallelworks.ChatMessage{Role: "assistant", Content: reply.text.String()}
	for _, call := range reply.calls {
		message.ToolCalls = append(message.ToolCalls, parallelworks.ToolCall{ID: new(call.id), Type: new("function"), Function: parallelworks.FunctionCall{Name: call.name, Arguments: call.args}})
	}
	return message
}

// soFar is the reply agy is making, up to the call before, with the results of its finished calls; nil once the conversation holds it.
func (t *antigravityTurn) soFar(before string) []parallelworks.ChatMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.replies) == 0 || t.replies[len(t.replies)-1].appended {
		return nil
	}
	reply := t.replies[len(t.replies)-1]
	message := t.replyMessageLocked(reply)
	if i := slices.IndexFunc(reply.calls, func(c *antigravityCall) bool { return c.id == before }); i >= 0 {
		message.ToolCalls = message.ToolCalls[:i]
	}
	if chatcontent.Text(message.Content) == "" && len(message.ToolCalls) == 0 {
		return nil
	}
	messages := []parallelworks.ChatMessage{message}
	for i, call := range message.ToolCalls {
		if outcome := reply.calls[i].outcome; outcome != nil {
			messages = append(messages, toolResultMessage(call, *outcome))
		}
	}
	return messages
}

// recordEarlierResults records the result of each call an earlier reply made that piko ran but agy hasn't reported yet.
func (t *antigravityTurn) recordEarlierResults(reply *antigravityReply) {
	t.mu.Lock()
	var pending []*antigravityCall
	for _, earlier := range t.replies {
		if earlier == reply {
			break
		}
		if !earlier.appended {
			continue
		}
		for _, call := range earlier.calls {
			if !call.recorded && call.outcome != nil {
				call.recorded = true
				pending = append(pending, call)
			}
		}
	}
	t.mu.Unlock()
	for _, call := range pending {
		t.recordResult(call, *call.outcome)
	}
}

func (t *antigravityTurn) recordResult(call *antigravityCall, outcome toolCallOutcome) {
	for _, notice := range outcome.hookNotices {
		t.emit.notice("\n*" + notice + "*\n")
	}
	for _, warning := range outcome.warnings {
		t.emit.warning(warning)
	}
	if t.shows(call.name) {
		t.emit.toolEnd(call.name, "", call.id, outcome.text, outcome.isError, outcome.images)
	}
	t.a.appendMessage(toolResultMessage(parallelworks.ToolCall{ID: new(call.id)}, outcome))
	t.mu.Lock()
	reply := call.reply
	reply.results++
	var reminders []string
	var todo string
	var handovers []handover
	if reply.results == len(reply.calls) {
		reminders, reply.reminders = reply.reminders, nil
		todo, reply.todo = reply.todo, ""
		handovers, reply.handovers = reply.handovers, nil
	}
	t.mu.Unlock()
	for _, reminder := range reminders {
		t.a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: systemReminder(reminder)})
	}
	if todo != "" {
		t.a.appendMessage(todoReminderMessage(todo))
	}
	t.a.handOver(handovers)
}

// finish records what the turn left unrecorded: a reply not yet in the conversation, and a result for each call agy never finished. broken marks a turn agy failed, not one the user stopped.
func (t *antigravityTurn) finish(broken bool) {
	t.mu.Lock()
	replies := slices.Clone(t.replies)
	t.mu.Unlock()
	for i, reply := range replies {
		t.mu.Lock()
		appended, calls := reply.appended, slices.Clone(reply.calls)
		last := i == len(replies)-1
		if !appended && last && len(calls) == 0 && broken && reply.text.Len() > 0 {
			text := interruptedAssistantContent(inference.Result{Content: reply.text.String()})
			reply.text.Reset()
			reply.text.WriteString(text)
		}
		empty := reply.text.Len() == 0 && len(calls) == 0
		t.mu.Unlock()
		if !empty {
			t.appendReply(reply)
		}
		for _, call := range calls {
			t.mu.Lock()
			recorded := call.recorded
			call.recorded = true
			outcome := call.outcome
			t.mu.Unlock()
			if recorded {
				continue
			}
			if outcome == nil {
				outcome = &toolCallOutcome{text: toolErrorText(t.ctx, call.name, errors.New("Antigravity ended without passing on its result")), isError: true}
			}
			t.recordResult(call, *outcome)
		}
	}
}
