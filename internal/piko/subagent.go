package piko

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// A stall budget, not a wall clock: it bounds how long a child may go
// without making progress, so a long task that keeps working is never cut
// off at a fixed age. It sits above the 10-minute ceiling on a single Bash
// call, so the slowest tool a child can run cannot trip it.
const defaultSubagentStallTimeout = 15 * time.Minute

// effectiveSubagentMaxTurns returns a child's step limit, or 0 for none, the default.
func effectiveSubagentMaxTurns(global, perAgent int) int {
	maxTurns := global
	if perAgent != 0 {
		maxTurns = perAgent
	}
	return max(0, maxTurns)
}

func effectiveSubagentTimeout(global, perAgent int) time.Duration {
	minutes := global
	if perAgent != 0 {
		minutes = perAgent
	}
	if minutes < 0 {
		return 0
	}
	if minutes == 0 {
		return defaultSubagentStallTimeout
	}
	return time.Duration(minutes) * time.Minute
}

var errSubagentStalled = errors.New("subagent stopped making progress")

func stalledError(d time.Duration) error {
	return fmt.Errorf("%w for %s", errSubagentStalled, d)
}

// withStallTimeout cancels the returned context once d passes with no call to
// touch, so only a child that has genuinely stopped making progress is cut off.
// A wall-clock deadline would instead kill a child that is still working, which
// is the common case for a long delegated task. The cancel cause carries
// DeadlineExceeded so the outcome reads as a stall rather than a user stop.
// holdStall stops the clock while a person is asked something or a nested turn, which keeps a clock of its own, is queued or runs.
func withStallTimeout(parent context.Context, d time.Duration) (context.Context, func(), func()) {
	ctx, cancel := context.WithCancelCause(parent)
	var mu sync.Mutex
	holds := 0
	timer := time.AfterFunc(d, func() { cancel(context.DeadlineExceeded) })
	touch := func() {
		mu.Lock()
		defer mu.Unlock()
		if timer != nil && holds == 0 && ctx.Err() == nil {
			timer.Reset(d)
		}
	}
	hold := func() (release func()) {
		mu.Lock()
		defer mu.Unlock()
		holds++
		if timer != nil {
			timer.Stop()
		}
		return func() {
			mu.Lock()
			holds--
			mu.Unlock()
			touch()
		}
	}
	stop := func() {
		mu.Lock()
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		mu.Unlock()
		cancel(context.Canceled)
	}
	return context.WithValue(ctx, stallHoldKey{}, hold), touch, stop
}

type stallHoldKey struct{}

// holdStall stops the stall watchdog ctx runs under. Released, it starts over with its whole budget, so a child that
// hangs after its answer is still cut off.
func holdStall(ctx context.Context) (release func()) {
	if hold, ok := ctx.Value(stallHoldKey{}).(func() func()); ok {
		return hold()
	}
	return func() {}
}

// endedByUserStop reports whether a child's context died because the user (or
// the calling turn) stopped it, as opposed to the stall watchdog firing. The
// watchdog cancels with a DeadlineExceeded cause, so ctx.Err() alone reads
// every stall as a cancellation.
func endedByUserStop(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled) && !errors.Is(context.Cause(ctx), context.DeadlineExceeded)
}

// stallError re-labels the watchdog's cancellation as a stall, so a child that
// stopped making progress is reported as a failure with a reason instead of
// being mistaken for a user stop (which is silent by design).
func stallError(ctx context.Context, err error, d time.Duration) error {
	if err == nil || !errors.Is(err, context.Canceled) || endedByUserStop(ctx) {
		return err
	}
	return stalledError(d)
}

// SubagentRequest is one delegated sub-task handed to a child agent.
type SubagentRequest struct {
	ID          string
	Description string
	Prompt      string
	refText     string // Prompt with its pastes as labels, which its @file references are read from; "" reads Prompt
	Type        string // optional custom agent type (subagent_type)
	Model       string // per-invocation model; wins over the type's model and the session's
	Background  bool   // detach from the calling turn; result queues for the next request
	Resume      bool   // ID names an existing child; run a follow-up turn on its retained context
	FromUser    bool   // Prompt is the user's own words (/subtask), not the main model's
	Effort      string // per-invocation effort; "" inherits the spawner's
	// SkillAllowedTools are a forked skill's trusted allowed-tools, granted for the child's first turn.
	SkillAllowedTools []string
	// skillActivation makes a forked skill active in its child, so the child reads the skill's files as an inline skill's turn does.
	skillActivation *SessionSkillActivation

	// forkHistory seeds a fork with the conversation as it stood at the call,
	// snapshotted by runSubagent before a detached spawn waits for a slot.
	forkHistory []parallelworks.ChatMessage

	// callID is the main conversation's call that made this request, set by runSubagent; "" for a nested one or a command.
	callID string

	// rootSessionId is snapshotted by runSubagent on the calling turn's
	// goroutine: a detached spawn reading it later would race /clear's id swap
	// and could persist its transcript under the fresh conversation.
	rootSessionId string
	// The spawning request can outlive its turn while waiting for a slot.
	remote bool
	// Written before the child returns, so a completion carries any direction received mid-turn.
	resultRemote *bool
	// epoch is snapshotted with rootSessionId: /clear advances it before
	// cancelling, so a detached spawn reading it later could adopt the new one.
	epoch int
	// resumeWait, set on a follow-up with no prompt, goes on with a task whose wait another daemon handed over.
	resumeWait *waitHandoff
	// started, set with resumeWait, is when that task began.
	started time.Time
}

func (req SubagentRequest) remoteOutcome() bool {
	return req.remote || req.resultRemote != nil && *req.resultRemote
}

// Markers prefixed to model-authored prompts sent to a child, so the child (and
// its transcript) can tell the main session's words from the user's own.
const (
	taskFromMainMarker      = "[Task from the main session]"
	followUpFromMainMarker  = "[Follow-up from the main session]"
	directionFromMainMarker = "[Direction from the main session]"
)

var mainAuthoredMarkers = []string{taskFromMainMarker, followUpFromMainMarker, directionFromMainMarker}

// mainAuthoredPrompt labels a prompt composed by the main session's model;
// prompts the user typed themselves (/subtask) pass through unmarked.
func mainAuthoredPrompt(marker string, req SubagentRequest) string {
	if req.FromUser {
		return req.Prompt
	}
	return marker + "\n" + req.Prompt
}

// agentColorOrAuto keeps a definition's declared color and otherwise derives a
// stable palette color from the task id, so every child gets a distinguishable
// dot and a revived child keeps the color it had.
func agentColorOrAuto(defColor, id string) string {
	if defColor != "" {
		return defColor
	}
	n := 0
	if v, ok := parseSubagentSeq(id); ok {
		n = int(v)
	}
	if n == 0 {
		for _, r := range id {
			n += int(r)
		}
	}
	palette := serverapi.AgentColorNames
	return palette[(n-1+len(palette))%len(palette)]
}

// subagentOutcome is a finished background task's result — or a running
// child's interim message — awaiting delivery to the model.
type subagentOutcome struct {
	remote      bool
	id          string
	description string
	content     string
	err         error
	interim     bool // a SendMessage from a still-running child, not a completion
	shellExit   *int
	// hint is what the model should know about shellExit, such as that the sandbox likely caused it.
	hint string
	// delivered runs once the conversation holds shellExit's notice.
	delivered func()
	// shellStopped says why this background command was stopped, as "by the user"; err is context.Canceled, so it wakes nothing.
	shellStopped string
	detached     bool // the result of a tool call send now left running; id is the call's
	elapsed      time.Duration
	monitorBatch *monitorBatch
	monitorEnd   string
}

type subagentWorkQueuedMsg struct{}

// queueSubagentOutcome holds a child's outcome (a background completion, a
// validation error, or an interim message) for the model's next request
// boundary, reporting whether it was accepted. It is keyed strictly on the
// child's spawn epoch: /clear and /resume both advance the epoch, so a child of
// an abandoned conversation is dropped even when the new conversation re-registers
// the same task id — otherwise its report (a fork's carries the whole prior
// conversation) would leak into and persist in the resumed session.
func (a *Agent) queueSubagentOutcome(r subagentOutcome, epoch int) bool {
	a.subagentsMu.Lock()
	if epoch != a.subagentEpoch {
		a.subagentsMu.Unlock()
		return false
	}
	a.recordSubagentOutcomeLocked(r)
	uiSend := a.uiSend
	a.subagentsMu.Unlock()
	// Nudge the daemon so an idle session can continue on this result instead of
	// waiting for the user's next message. A cancellation is the user stopping
	// work — never wake the session over it; the outcome still delivers at the
	// next real turn.
	if uiSend != nil && !errors.Is(r.err, context.Canceled) {
		uiSend(subagentWorkQueuedMsg{})
	}
	return true
}

func (a *Agent) recordSubagentOutcomeLocked(r subagentOutcome) {
	if !r.interim {
		delete(a.backgroundRuns, r.id)
		stopped := a.stoppedRuns[r.id]
		delete(a.stoppedRuns, r.id)
		if child := a.subagents[r.id]; child != nil && child.betweenTaskTurns.Swap(false) {
			// A stop before the continuation takes its slot leaves no turn to update the task's status.
			if run := a.subagentRuns[r.id]; run != nil && run.active == 0 {
				run.status, run.ended = endedAs(r.err != nil, errors.Is(r.err, context.Canceled)), time.Now()
			}
		}
		if stopped && errors.Is(r.err, context.Canceled) {
			return
		}
	}
	a.pendingResults = append(a.pendingResults, r)
}

// PendingSubagentWork reports whether queued completions or interim messages
// await delivery to the model. User-canceled outcomes don't count: the user
// stopped that work, so it must not wake the session; the cancellation notice
// still delivers at the next real turn.
func (a *Agent) PendingSubagentWork() bool {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	return a.pendingSubagentWorkLocked()
}

func (a *Agent) pendingSubagentWorkLocked() bool {
	for _, r := range a.pendingResults {
		if !errors.Is(r.err, context.Canceled) {
			return true
		}
	}
	return false
}

// pendingBackgroundAgents counts the background tasks still running or holding a result the model hasn't read; background commands aren't agents.
func (a *Agent) pendingBackgroundAgents() int {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	pending := map[string]bool{}
	maps.Copy(pending, a.backgroundRuns)
	for _, r := range a.pendingResults {
		if r.shellExit == nil && !r.detached && r.monitorBatch == nil && r.monitorEnd == "" && !errors.Is(r.err, context.Canceled) {
			pending[r.id] = true
		}
	}
	return len(pending)
}

// backgroundTask is a background agent or command still running.
type backgroundTask struct {
	id, kind, label string
}

// runningBackgroundWork lists the background agents, commands and detached calls still running.
func (a *Agent) runningBackgroundWork() []backgroundTask {
	a.subagentsMu.Lock()
	ids := slices.SortedFunc(maps.Keys(a.backgroundRuns), compareTaskIds)
	work := make([]backgroundTask, 0, len(ids)+len(a.detachedCalls))
	for _, id := range ids {
		work = append(work, backgroundTask{id: id, kind: "agent", label: cmp.Or(a.taskDescriptionLocked(id), id)})
	}
	for _, id := range slices.Sorted(maps.Keys(a.detachedCalls)) {
		work = append(work, backgroundTask{id: id, kind: "call", label: a.detachedCalls[id]})
	}
	a.subagentsMu.Unlock()
	for _, s := range a.Shells() {
		work = append(work, backgroundTask{id: s.ID, kind: "command", label: s.Command})
	}
	return work
}

func (a *Agent) takePendingSubagentResults() []subagentOutcome {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	pending := a.pendingResults
	if slices.ContainsFunc(pending, func(r subagentOutcome) bool { return r.remote }) {
		a.engine.SetRemoteTurn(true)
	}
	a.pendingResults = nil
	return pending
}

// deliverPendingSubagentResults appends queued background completions as
// user-role notices, so the model sees each exactly once at a request boundary,
// and surfaces each delivery on the session transcript so the user can see the
// moment a child's words reached the main conversation.
func (a *Agent) deliverPendingSubagentResults() int {
	pending := a.takePendingSubagentResults()
	a.handOver(a.subagentHandovers(pending))
	return len(pending)
}

// subagentHandovers are the notices of queued background completions, each with the event that shows it on the transcript once it joins the conversation.
func (a *Agent) subagentHandovers(pending []subagentOutcome) []handover {
	handovers := make([]handover, 0, len(pending))
	notice := func(content string, event *AgentStreamEvent) {
		h := handover{message: parallelworks.ChatMessage{Role: "user", Content: content}}
		if event != nil {
			h.joined = func() { a.emitSubagent(*event) }
		}
		handovers = append(handovers, h)
	}
	for _, r := range pending {
		// The description is spawner-chosen; a nested (depth >= 2) spawner is a
		// subagent, so it is untrusted — neutralize it before it lands inside a
		// harness notice, or it could close this notice's bracket and forge
		// another completion block in the root conversation.
		desc := sanitizeNoticeField(r.description)
		if r.shellStopped != "" {
			notice(fmt.Sprintf("[Background command %s (%s) was stopped %s]\n(use BashOutput with bash_id %s to read its output)", r.id, desc, r.shellStopped, r.id), nil)
			continue
		}
		if r.monitorBatch != nil || r.monitorEnd != "" {
			content := monitorNotice(r, desc)
			notice(content, &AgentStreamEvent{Type: "subagent_delivered", ID: r.id, Notice: content})
			continue
		}
		if r.shellExit != nil {
			content := fmt.Sprintf("[Background command %s (%s) exited with code %d]\n(use BashOutput with bash_id %s to read its output)", r.id, desc, *r.shellExit, r.id)
			if r.hint != "" {
				content += "\n(" + r.hint + ")"
			}
			notice(content, &AgentStreamEvent{Type: "subagent_delivered", ID: r.id, Result: fmt.Sprintf("exited with code %d", *r.shellExit), Notice: content})
			if r.delivered != nil {
				last := &handovers[len(handovers)-1]
				show := last.joined
				last.joined = func() {
					show()
					r.delivered()
				}
			}
			continue
		}
		if r.detached {
			// Untrusted tool output in a user-role message: escape its notice and tag imitations as a child's report's are.
			notice(fmt.Sprintf(detachedResultPrefix+"%s (%s), which kept running after the user's message]\n%s", r.id, desc, scanSubagentReport(r.content)), nil)
			continue
		}
		if errors.Is(r.err, context.Canceled) {
			// The user stopped this child and the TUI drew the stop then; tell only
			// the model, so it doesn't wait for a result that never comes.
			notice(fmt.Sprintf("[Background subagent %s (%s) was interrupted by the user and returned no result]\n(pass %s as task_id to resume it)", r.id, desc, r.id), nil)
			continue
		}
		body := r.content
		verb := "completed"
		if r.err != nil {
			body = "Error: " + r.err.Error()
			if partial := strings.TrimSpace(r.content); partial != "" {
				body += "\n\nPartial output:\n" + partial
			}
			verb = "failed"
		}
		if d := r.elapsed.Truncate(time.Second); d > 0 {
			verb += " after " + d.String()
		}
		footer := fmt.Sprintf("\n(pass %s as task_id for follow-up work in the same context)", r.id)
		if _, ok := errors.AsType[unreadTaskError](r.err); ok {
			footer = fmt.Sprintf("\n(pass %s as task_id to retry: it never read its task, so a follow-up sends that task again ahead of yours)", r.id)
		} else if _, ok := errors.AsType[subagentLimitError](r.err); ok {
			footer = "" // It never started, so its id resumes nothing.
		}
		content := fmt.Sprintf("[Background subagent %s (%s) %s]\n%s%s", r.id, desc, verb, body, footer)
		if r.interim {
			content = fmt.Sprintf("[Message from subagent %s (%s) — it is still working]\n%s\n(pass %s as task_id to send it direction)", r.id, desc, body, r.id)
		}
		notice(content, &AgentStreamEvent{Type: "subagent_delivered", ID: r.id, Result: previewLine(body), Content: body, Notice: content})
	}
	return handovers
}

// sanitizeNoticeField neutralizes a subagent-authored label before it is
// interpolated into a harness notice the root model reads: newlines or brackets
// could close this notice's bracket and forge another one, and harness-tag
// imitations (<system-reminder> …) get the same backslash escaping the report
// body receives. It is length-capped so a nested spawner can't push arbitrary
// text into the root context on every interim message.
func sanitizeNoticeField(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "[", `\[`)
	s = strings.ReplaceAll(s, "]", `\]`)
	s = scanHarnessTag.ReplaceAllString(s, `<$1\$2`)
	return textutil.Clip(s, 200)
}

// previewLine reduces a delivered report to its first non-empty line, clipped
// for a one-line transcript notice.
func previewLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return textutil.Clip(s, 70)
		}
	}
	return ""
}

const detachedResultPrefix = "[Result of detached call "

// subagentNoticePrefixes open the user-role messages deliverPendingSubagentResults
// writes: a child's queued report or interim message entering the conversation.
// A monitor's carries its id, so a log line such as "[Monitor] ok" isn't read as one.
var subagentNoticePrefixes = []string{"[Background subagent ", "[Message from subagent ", "[Background command ", detachedResultPrefix, "[Monitor monitor-"}

// shownDetachedResult is a detached call's result notice as people read it: shownToolResult of the tool its header names.
func shownDetachedResult(notice string) string {
	rest, ok := strings.CutPrefix(notice, detachedResultPrefix)
	if !ok {
		return notice
	}
	_, tool, _ := strings.Cut(rest, " (")
	tool, _, _ = strings.Cut(tool, ")")
	return shownToolResult(tool, notice)
}

// isSubagentNotice reports whether a user-role message is a delivered subagent
// result rather than something a person typed.
func isSubagentNotice(text string) bool {
	t := strings.TrimSpace(text)
	for _, p := range subagentNoticePrefixes {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

// isSyntheticUserMessage reports whether a user-role message was written by the
// harness rather than typed by a person: recorded `!` shell blocks, delivered
// subagent results, and main-authored prompts to a child. These never identify
// a session, so pickers skip them when choosing a preview.
func isSyntheticUserMessage(text string) bool {
	if isSubagentNotice(text) {
		return true
	}
	// A goal's turn directives and the loop steps it files are the harness
	// talking: counting them inflates the session's message count, and previewing
	// one would show raw markup where the user's own words belong.
	if isInjectedContext(text) {
		return true
	}
	t := strings.TrimSpace(text)
	prefixes := append([]string{
		"<shell-input>", "<command-input>", "<" + goalProgressTag + ">",
		"[Your previous message was empty",
	}, mainAuthoredMarkers...)
	for _, p := range prefixes {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

// queueSubagentMessage holds a running child's interim SendMessage for the
// root model's next request boundary, and surfaces it on the child's live
// block so the user sees the child spoke up. It reports false when the session
// is no longer listening (cleared), so the child isn't told a message landed.
func (a *Agent) queueSubagentMessage(id, description, message string, epoch int, remote bool) bool {
	if !a.queueSubagentOutcome(subagentOutcome{id: id, description: description, content: scanSubagentReport(message), interim: true, remote: remote}, epoch) {
		return false
	}
	a.emitSubagent(AgentStreamEvent{Type: "subagent_action", ID: id, Content: "sent a message to the session"})
	return true
}

// SpawnSubagentFunc runs a delegated sub-task in an isolated child agent and
// returns its final summary; backgrounded reports that the task detached and
// the summary is only a start notice. Injected into the Task tool.
type SpawnSubagentFunc = func(ctx context.Context, req SubagentRequest) (result string, backgrounded bool, err error)

// subagentPreamble tells the child what it actually is: the working-tree
// sentence must match real isolation and the capability sentence must match
// whether this child received the Task tool, or the child misreports where its
// changes live and underuses what it has.
func subagentPreamble(isolated, canNest, canMessage, forked bool) string {
	tree := "You share the session's working tree but see none of its conversation."
	if forked {
		tree = "You are a fork of the session's conversation: the history above is context you already share with it. You share the session's working tree."
	}
	if isolated {
		tree = "You run in an isolated git worktree copy of the repository: your changes stay in this worktree and do not appear in the session's main working tree. You see none of the session's conversation."
	}
	caps := "You cannot ask the user questions or spawn further subagents"
	if canNest {
		caps = "You cannot ask the user questions, but you may delegate independent sub-tasks with your own Task tool"
	}
	msg := ""
	if canMessage {
		msg = " You may surface a load-bearing interim finding or blocker to the main session with the SendMessage tool and keep working; direction from the session may likewise arrive mid-task as a [Direction from the main session] message — treat it as part of your task."
	}
	return "\n\nYou are a subagent handling one delegated task. " + tree + " " + caps + "; permission-gated commands request the user's approval and may be denied (in non-interactive runs they fail closed) — adapt or report the limitation in your summary." + msg + " Do the task, then return a concise summary of what you found or did."
}

// specializationSuffix frames an agent definition's prompt under the heading
// every spawn path appends to its system prompt.
func specializationSuffix(prompt string) string {
	if prompt == "" {
		return ""
	}
	return "\n\n# Your specialization\n" + prompt
}

// clampChildMode resolves a definition's requested permission mode, never
// widening past the session's own; a non-empty note reports a clamp.
func clampChildMode(sessionMode permissions.Mode, def agentdef.Def) (permissions.Mode, string) {
	requested, ok := permissions.ParseMode(def.PermissionMode)
	if !ok {
		return sessionMode, ""
	}
	clamped := clampMode(sessionMode, requested)
	if clamped != requested {
		return clamped, fmt.Sprintf("permissionMode %s clamped to %s", requested, clamped)
	}
	return clamped, ""
}

// applyChildFraming stamps the child's preamble and specialization suffix and
// returns its full system prompt, so spawn and rehydrate cannot frame a child
// differently. Capabilities come from the child's own registry: depth alone
// would claim a Task tool that an allowlist/denylist scope dropped.
func (child *Agent) applyChildFraming(ctx context.Context, workspace string, mode permissions.Mode, isolated, forked bool, def agentdef.Def) (string, string) {
	tools := !child.ToolsEffectivelyDisabled()
	suffix := subagentPreamble(isolated, tools && child.hasTool("Task"), tools && child.hasTool("SendMessage"), forked)
	suffix += specializationSuffix(def.Prompt)
	skipped := child.setPromptFraming(ctx, suffix, def.Skills)
	return buildSystemPrompt(ctx, child.projectInstructions(ctx, workspace), workspace, mode, "", child.Tools(), child.skillsSnapshot(), child.ToolsEffectivelyDisabled()) + child.promptSuffix(), skippedSkillsNote(skipped)
}

func skippedSkillsNote(skipped []string) string {
	if len(skipped) == 0 {
		return ""
	}
	return "skills not preloaded (unknown or not model-invocable): " + strings.Join(skipped, ", ")
}

// backgroundStartedPrefix opens the detachment notice a background spawn
// returns in place of a task result.
const backgroundStartedPrefix = "Started background subagent"

// backgroundMovedPrefix opens the result of a foreground task send now moved to the background.
const backgroundMovedPrefix = "The user sent a message while subagent"

const (
	// maxConcurrentSubagents bounds how many delegated tasks run at once; excess
	// Task calls wait for a slot.
	maxConcurrentSubagents = 10
	// subagentLimitWindow is how long a started subagent counts toward its session's limit.
	subagentLimitWindow = 24 * time.Hour
	// defaultSubagentDailyLimit is a runaway-model backstop on spawns within subagentLimitWindow.
	defaultSubagentDailyLimit = 200
)

// subagentRoot returns the session's root agent, which owns the child registry,
// spawn budget, pending results, and UI surfaces for every nesting depth.
func (a *Agent) subagentRoot() *Agent {
	if a.parentRoot != nil {
		return a.parentRoot
	}
	return a
}

// runSubagent dispatches a delegated task: background requests detach from the
// calling turn and queue their result; foreground requests block until done.
// Resume requests run a follow-up turn on an existing child's retained context.
func (a *Agent) runSubagent(ctx context.Context, req SubagentRequest) (string, bool, error) {
	// A hook approving the delegating Task call must not silently approve every
	// tool the subagent then runs: start the child with a clean permission slate.
	ctx = hooks.WithoutPreApproved(ctx)
	if !req.Resume && req.Type != "" && req.Type != "fork" {
		if err := a.approveAgentType(ctx, req.Type); err != nil {
			return "", false, err
		}
	}
	root := a.subagentRoot()
	req.rootSessionId = root.sessionId
	if a.depth == 0 {
		req.callID = toolCallID(ctx)
	}
	req.epoch = root.currentSubagentEpoch()
	req.remote, _ = a.preloadOrigin(ctx)
	req.resultRemote = new(bool)
	run := a.runSubagentBlocking
	if req.Resume {
		run = a.resumeSubagentBlocking
	} else if req.Type == "fork" {
		// Snapshot "the conversation up to now" at the call itself: a detached
		// spawn may wait minutes for a free slot, and cloning later would both
		// capture turns the fork was never promised and race the live history.
		// A call that started while its reply streamed takes the reply as far as it got.
		req.forkHistory = a.snapshotThrough(toolCallID(ctx))
	}
	if req.Background {
		// Without a TUI (one-shot mode) there is no later turn to deliver the
		// result into, so run inline rather than losing the work at exit. Nested
		// spawners run inline too: queued results deliver into the ROOT
		// conversation, which is not where a nested spawner would look for them.
		// Mid-task direction also stays inline: it returns immediately anyway,
		// and detaching it would only turn the delivery note into a stale notice.
		if a.uiSend == nil || a.depth > 0 || (req.Resume && a.resumeTargetMidTask(req.ID)) {
			req.Background = false
		} else {
			return a.startBackgroundSubagent(ctx, req, run), true, nil
		}
	}
	defer timeAsDelegated(ctx)()
	if moved := moveSignal(ctx); moved != nil && a.uiSend != nil && a.depth == 0 {
		return a.runMovableSubagent(ctx, req, run, moved)
	}
	out, err := run(ctx, req)
	if req.remoteOutcome() {
		a.engine.SetRemoteTurn(true)
	}
	return out, false, err
}

// runMovableSubagent runs a foreground task that send now can move to the background, where it reports like a background spawn.
func (a *Agent) runMovableSubagent(ctx context.Context, req SubagentRequest, run func(context.Context, SubagentRequest) (string, error), moved <-chan struct{}) (string, bool, error) {
	root := a.subagentRoot()
	epoch := req.epoch
	type outcome struct {
		content string
		err     error
	}
	start := time.Now()
	task := startLetGo(ctx, func(childCtx context.Context) outcome {
		content, err := run(childCtx, req)
		return outcome{content, err}
	}, func(p any) outcome { return outcome{err: fmt.Errorf("subagent panicked: %v", p)} })
	o, letGo := task.wait(moved)
	if !letGo {
		if req.remoteOutcome() {
			a.engine.SetRemoteTurn(true)
		}
		return o.content, false, o.err
	}
	root.registerBackgroundRun(req.ID, func() { task.cancel(context.Canceled) }, epoch)
	root.emitSubagent(AgentStreamEvent{Type: "subagent_start", ID: req.ID, CallID: req.callID, Name: req.Description, Args: req.Prompt, Background: true, AgentType: root.subagentAgentType(req)})
	task.finish(func(o outcome) {
		root.dropCancelIfUnregistered(req.ID)
		a.endBackgroundRun(ctx, req, o.content, o.err, time.Since(start), epoch)
	})
	return fmt.Sprintf("%s %s (%s) ran, so it moved to the background and keeps working. Its result will be delivered to you when it completes; answer the message now, and do not wait or poll. Pass %s as task_id to send it follow-up work.", backgroundMovedPrefix, req.ID, req.Description, req.ID), true, nil
}

// subagentAgentType is the agent type a task's start names: the spawn's, or a follow-up's child's.
func (a *Agent) subagentAgentType(req SubagentRequest) string {
	if !req.Resume {
		return req.Type
	}
	a.subagentsMu.Lock()
	child := a.subagents[req.ID]
	a.subagentsMu.Unlock()
	if child == nil || child.session == nil {
		return ""
	}
	return child.session.AgentType
}

// availableSubagentTypes lists what subagent_type accepts. "fork" is always
// valid and is not an agent definition.
func availableSubagentTypes(names []string) string {
	shown := make([]string, 0, len(names)+1)
	for _, name := range names {
		shown = append(shown, promptLine(name))
	}
	return "available types: " + strings.Join(append(shown, "fork"), ", ")
}

// childToolScope keeps tool authority monotone across generations: only-lists
// intersect, deny-lists accumulate, and a disjoint allowlist errors rather
// than producing a toolless child.
func childToolScope(parentOnly, parentDeny, defOnly, defDeny []string) (only, deny []string, err error) {
	deny = slices.Clone(parentDeny)
	for _, d := range defDeny {
		if !slices.Contains(deny, d) {
			deny = append(deny, d)
		}
	}
	switch {
	case len(parentOnly) == 0:
		only = defOnly
	case len(defOnly) == 0:
		only = parentOnly
	default:
		for _, t := range defOnly {
			if slices.Contains(parentOnly, t) {
				only = append(only, t)
			}
		}
		if len(only) == 0 {
			return nil, nil, fmt.Errorf("its tools (%s) are all outside this agent's restricted set (%s)",
				strings.Join(defOnly, ", "), strings.Join(parentOnly, ", "))
		}
	}
	return only, deny, nil
}

func resolveAgentMCPServers(configured func(name string) bool, entries []agentdef.MCPServer) (map[string]settings.MCPServerConfig, string) {
	var inline map[string]settings.MCPServerConfig
	var skipped []string
	for _, e := range entries {
		switch {
		case e.Err != "":
			if e.Name != "" {
				skipped = append(skipped, e.Name+" ("+e.Err+")")
			} else {
				skipped = append(skipped, e.Err)
			}
		case e.Config == nil:
			if !configured(e.Name) {
				skipped = append(skipped, e.Name+" (not configured in this session)")
			}
		case configured(e.Name):
			skipped = append(skipped, e.Name+" (already configured in this session; sharing that connection)")
		default:
			if inline == nil {
				inline = map[string]settings.MCPServerConfig{}
			}
			inline[e.Name] = *e.Config
		}
	}
	note := ""
	if len(skipped) > 0 {
		note = "mcp servers skipped: " + strings.Join(skipped, "; ")
	}
	return inline, note
}

func withInlineMCPServers(base, inline map[string]settings.MCPServerConfig) map[string]settings.MCPServerConfig {
	if len(inline) == 0 {
		return base
	}
	merged := make(map[string]settings.MCPServerConfig, len(base)+len(inline))
	maps.Copy(merged, base)
	maps.Copy(merged, inline)
	return merged
}

func (a *Agent) hasMCPServer(name string) bool {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	_, ok := a.mcpStatus[name]
	return ok
}

func (a *Agent) liveSubagents() []*Agent {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	return slices.Collect(maps.Values(a.subagents))
}

// preservePartialOutput converts a provider failure that cut the child off
// after it already produced text into a partial result with a note, so the
// work isn't discarded. Cancellation (interrupt/stop) and a wait handed to the next daemon keep their error.
func preservePartialOutput(ctx context.Context, content string, err error, partial *strings.Builder, background bool) (string, error) {
	_, handedOff := errors.AsType[*waitHandoff](err)
	if err == nil || handedOff || endedByUserStop(ctx) || strings.TrimSpace(partial.String()) == "" {
		return content, err
	}
	content = partial.String() + "\n\n[subagent cut off by an error before finishing its task: " + err.Error() + "]"
	if background {
		return content, err
	}
	return content, nil
}

// stoppedChildResult renders an inline child the user stopped from the switcher
// as a plain outcome instead of an error: the calling turn is still alive, and
// a raw "context canceled" reads to the model as a transient failure worth
// re-spawning the work the user just killed. A background child keeps its
// cancellation error — its own delivery path already reports the interruption.
func stoppedChildResult(ctx context.Context, req SubagentRequest, partial string, err error) (string, bool) {
	if req.Background || !errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return "", false
	}
	msg := fmt.Sprintf("[Subagent %s was stopped by the user before finishing; do not restart it unless asked]", req.ID)
	if p := strings.TrimSpace(partial); p != "" {
		msg += "\n\nWhat it produced before stopping:\n" + p
	}
	return msg, true
}

// resumeTargetMidTask reports whether a task_id follow-up would hit a child
// that is still running its current turn.
func (a *Agent) resumeTargetMidTask(id string) bool {
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	child := root.subagents[id]
	root.subagentsMu.Unlock()
	return child != nil && child.takingDirection()
}

// startBackgroundSubagent runs the task without the calling turn's cancellation:
// the child must outlive the turn, stoppable only via its registered cancel
// (x / ctrl+x / clear). The outcome queues for delivery at the model's next
// request boundary.
func (a *Agent) startBackgroundSubagent(parentCtx context.Context, req SubagentRequest, run func(context.Context, SubagentRequest) (string, error)) string {
	root := a.subagentRoot()
	epoch := req.epoch
	ctx, cancel := context.WithCancel(context.WithoutCancel(parentCtx))
	// Registered before the goroutine starts: the spawn may wait behind the
	// concurrency cap or worktree setup, and x / ctrl+x must reach it there
	// too — not let it start running after the user stopped everything.
	root.registerBackgroundRun(req.ID, cancel, epoch)
	a.launchBackgroundRun(ctx, cancel, req, run)
	return fmt.Sprintf("%s %s (%s). Its result will be delivered to you when it completes; continue with other work or end your turn — do not wait or poll. Pass %s as task_id to send it follow-up work.", backgroundStartedPrefix, req.ID, req.Description, req.ID)
}

func (a *Agent) launchBackgroundRun(ctx context.Context, cancel context.CancelFunc, req SubagentRequest, run func(context.Context, SubagentRequest) (string, error)) {
	root, epoch := a.subagentRoot(), req.epoch
	start := cmp.Or(req.started, time.Now())
	go func() {
		defer cancel()
		defer root.dropCancelIfUnregistered(req.ID)
		// A panic in a detached child must not take down the whole session.
		defer func() {
			if r := recover(); r != nil {
				a.queueSubagentOutcome(subagentOutcome{id: req.ID, description: req.Description, remote: req.remoteOutcome(), err: fmt.Errorf("subagent panicked: %v", r), elapsed: time.Since(start)}, epoch)
			}
		}()
		content, err := run(ctx, req)
		a.endBackgroundRun(ctx, req, content, err, time.Since(start), epoch)
	}()
}

// endBackgroundRun queues a background task's outcome, or keeps the wait it ended for a handoff for the session's next daemon to resume.
func (a *Agent) endBackgroundRun(ctx context.Context, req SubagentRequest, content string, err error, elapsed time.Duration, epoch int) {
	if handoff, ok := errors.AsType[*waitHandoff](err); ok {
		a.keepTaskWait(ctx, handedOffTaskWait{
			Task: req.ID, Description: req.Description, Started: time.Now().Add(-elapsed),
			ResumeAt: handoff.resumeAt, Outage: handoff.outage, Remote: req.remoteOutcome(), Retry: handoff.retry,
		}, epoch)
		return
	}
	a.queueSubagentOutcome(subagentOutcome{id: req.ID, description: req.Description, remote: req.remoteOutcome(), content: content, err: err, elapsed: elapsed}, epoch)
}

// handedOffTaskWait is the usage-limit or outage wait a background task ended so its daemon could hand the session over.
type handedOffTaskWait struct {
	Task        string  `json:"task"`
	Description string  `json:"description,omitempty"`
	Model       string  `json:"model,omitempty"`
	Backend     string  `json:"backend,omitempty"`
	BuiltInType string  `json:"builtInType,omitempty"`
	Effort      string  `json:"effort,omitempty"`
	Allocation  *string `json:"allocation,omitempty"`
	// Started is when the task began, which the run resuming it reports its time from.
	Started time.Time `json:"started,omitzero"`
	handedOffLimitWait
}

// taskWaitKeptMsg tells the daemon a background task ended its wait for a handoff, which it resumes itself once the handoff no longer runs.
type taskWaitKeptMsg struct{}

type taskWait struct {
	handedOffTaskWait
	claimed bool // A daemon resuming this wait must not hand it over again.
}

func (a *Agent) keepTaskWait(ctx context.Context, wait handedOffTaskWait, epoch int) {
	a.subagentsMu.Lock()
	if epoch != a.subagentEpoch {
		a.subagentsMu.Unlock()
		return
	}
	if _, stopped := a.stoppedRuns[wait.Task]; stopped {
		a.stopTaskWaitLocked(wait)
		a.subagentsMu.Unlock()
		return
	}
	// Direction the task took as its wait ended is held only here, so it waits on here rather than move without it.
	child := a.subagents[wait.Task]
	here := child != nil && child.hasPendingNotes()
	a.stageTaskWaitLocked(wait, here)
	uiSend := a.uiSend
	a.subagentsMu.Unlock()
	if here {
		a.resumeTaskWaits(ctx, []handedOffTaskWait{wait}, epoch)
	} else if uiSend != nil {
		uiSend(taskWaitKeptMsg{})
	}
}

// Stage before publishing the adopted session, so a stop or clear can reach every wait before its turn starts.
func (a *Agent) stageTaskWaits(waits []handedOffTaskWait) int {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	for _, wait := range waits {
		a.stageTaskWaitLocked(wait, true)
	}
	return a.subagentEpoch
}

func (a *Agent) stageTaskWaitLocked(wait handedOffTaskWait, claimed bool) {
	if a.taskWaits == nil {
		a.taskWaits = map[string]taskWait{}
	}
	if a.backgroundRuns == nil {
		a.backgroundRuns = map[string]bool{}
	}
	a.backgroundRuns[wait.Task] = true
	a.taskWaits[wait.Task] = taskWait{wait, claimed}
	if child := a.subagents[wait.Task]; child != nil {
		child.betweenTaskTurns.Store(true)
		a.subagentRunLocked(wait.Task).started = wait.Started
	}
}

func (a *Agent) handedOffTaskWaits() []handedOffTaskWait {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	return a.unclaimedTaskWaitsLocked()
}

func (a *Agent) unclaimedTaskWaitsLocked() []handedOffTaskWait {
	var waits []handedOffTaskWait
	for _, wait := range a.taskWaits {
		if wait.claimed {
			continue
		}
		// A command may have changed the child since the wait was filed.
		if child := a.subagents[wait.Task]; child != nil {
			wait.Model, wait.Effort, wait.Allocation = child.Model(), child.Effort(), new(child.Allocation())
			wait.Backend = backends.ForModel(wait.Model).Name()
			if !child.hasCustomTaskType() {
				wait.BuiltInType = child.agentType
			}
		}
		waits = append(waits, wait.handedOffTaskWait)
	}
	slices.SortFunc(waits, func(x, y handedOffTaskWait) int { return compareTaskIds(x.Task, y.Task) })
	return waits
}

func (a *Agent) takeTaskWaits() ([]handedOffTaskWait, int) {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	waits := a.unclaimedTaskWaitsLocked()
	for _, wait := range waits {
		a.taskWaits[wait.Task] = taskWait{wait, true}
	}
	return waits, a.subagentEpoch
}

// errTaskWaitLost is the outcome of a task whose handed-over wait found no subagent to go on in.
var errTaskWaitLost = errors.New("piko updated while this task waited out a usage limit or an outage, and could not revive it to go on; start the task again")

// resumeTaskWaits starts a background run that waits on, then goes on, for each handed-over task of conversation epoch.
func (a *Agent) resumeTaskWaits(ctx context.Context, waits []handedOffTaskWait, epoch int) {
	for _, wait := range waits {
		a.subagentsMu.Lock()
		if epoch != a.subagentEpoch {
			a.subagentsMu.Unlock()
			return
		}
		if !a.taskWaits[wait.Task].claimed {
			a.subagentsMu.Unlock()
			continue // stopped before its turn started
		}
		delete(a.taskWaits, wait.Task)
		if a.subagents[wait.Task] == nil {
			a.subagentsMu.Unlock()
			a.queueSubagentOutcome(subagentOutcome{id: wait.Task, description: wait.Description, remote: wait.Remote, err: errTaskWaitLost}, epoch)
			continue
		}
		// Swap the wait for its continuation's cancel under the same lock a stop takes.
		runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		a.replaceSubagentCancelLocked(wait.Task, cancel)
		a.subagentsMu.Unlock()
		req := SubagentRequest{ID: wait.Task, Description: wait.Description, Background: true, Resume: true, remote: wait.Remote, resultRemote: new(bool), epoch: epoch, resumeWait: &waitHandoff{resumeAt: wait.ResumeAt, outage: wait.Outage, retry: wait.Retry}, started: wait.Started}
		a.launchBackgroundRun(runCtx, cancel, req, a.resumeSubagentBlocking)
	}
}

// resumeSubagentBlocking runs a follow-up turn on a live child, reusing its
// conversation. The follow-up serializes behind whatever the child is doing and
// counts against the concurrency slots, but not the per-session spawn budget.
func (a *Agent) resumeSubagentBlocking(ctx context.Context, req SubagentRequest) (string, error) {
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	if req.resumeWait != nil && req.epoch != root.subagentEpoch {
		root.subagentsMu.Unlock()
		return "", context.Canceled
	}
	child := root.subagents[req.ID]
	// A child may resume only the children it spawned, never an arbitrary
	// sibling in the flat root registry: the id list it can see and the target
	// it can drive are both scoped to its own descendants so a restricted agent
	// cannot proxy through a more-privileged one.
	var live []string
	for id, c := range root.subagents {
		if c.spawnedBy == a {
			live = append(live, id)
		}
	}
	slices.Sort(live)
	root.subagentsMu.Unlock()
	if child == nil || child.spawnedBy != a {
		if len(live) == 0 {
			return "", fmt.Errorf("no live subagent %q: none exist in this session (cleared or never-started ids cannot be resumed)", req.ID)
		}
		return "", fmt.Errorf("no live subagent %q; live ids: %s", req.ID, strings.Join(live, ", "))
	}

	// A follow-up to a child that is mid-task is course correction, not a new
	// turn: it injects at the child's next model-call boundary and this call
	// returns immediately, so the sender isn't serialized behind the whole task.
	// A resumed wait has nothing to say, and goes on behind whatever the child is doing.
	if req.resumeWait == nil {
		if _, delivered := root.directSubagent(child, req.ID, userNote{text: mainAuthoredPrompt(directionFromMainMarker, req), remote: req.remote}); delivered {
			return fmt.Sprintf("Subagent %s is mid-task; your message was delivered as course correction at its next step (if its turn finishes first, it leads off the follow-up turn instead). Its result still arrives via the original call (or as a background completion).", req.ID), nil
		}
	}
	// A child on Claude Code asked for Claude Code's default runs on the model it recommends, which a child spawned on the default was already named; when Claude Code can't say, it keeps its model.
	if req.Model == claudeCodeDefaultModel && runsOnClaudeCode(child.Model()) {
		req.Model = child.claudeModels.recommendedFor(ctx, child.currentClient(), child.ClaudeAccount())
	}
	if err := refuseClaudeCodeDefault(req.Model, child.Model()); err != nil {
		return "", err
	}

	// Nested resumers ride the parent's slot for the same reason spawns do
	// (runSubagentBlocking): the parent blocks holding a slot, so taking a
	// second one from the shared root pool could deadlock.
	if a.depth == 0 {
		root.subagentsMu.Lock()
		slots := root.subagentSlots
		root.subagentsMu.Unlock()
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		defer func() { <-slots }()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	childCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	agentType := ""
	if child.session != nil {
		agentType = child.session.AgentType
	}
	root.beginSubagentRun(req.ID)
	root.emitSubagent(AgentStreamEvent{Type: "subagent_start", ID: req.ID, CallID: req.callID, Name: req.Description, Args: req.Prompt, Background: req.Background, Color: child.agentColor, AgentType: agentType})
	// The child is shared: two concurrent resumes of the same task_id (or a
	// resume racing a switcher prompt) both reach here, so register this turn's
	// cancel and mutate its model only inside the acquired turn window
	// (runChildTurn's setup hook) — otherwise a queued resume would overwrite the
	// running turn's cancel and Stop would miss the turn actually in flight.
	content, err := runChildTurn(root, child, childCtx, req, followUpFromMainMarker, func() {
		if req.resumeWait == nil {
			root.replaceSubagentCancel(req.ID, cancel)
		}
		if req.Model != "" {
			// A per-invocation model sticks: the child stays on it for later turns.
			child.SetModel(req.Model)
		}
	})
	if stopped, ok := stoppedChildResult(ctx, req, content, err); ok {
		return stopped, nil
	}
	return content, err
}

// childDepthLimit lets a forked skill's subagent start its own subagents up to forkedSkillMaxDepth, unless the session turned subagents off.
func (a *Agent) childDepthLimit(spec childSpec) int {
	if spec.forkedSkill != "" && !a.subagentRoot().taskDisabled() {
		return max(forkedSkillMaxDepth, a.depthLimit())
	}
	return a.depthLimit()
}

func forkedSkillName(req SubagentRequest) string {
	if req.skillActivation == nil {
		return ""
	}
	return req.skillActivation.Name
}

// childSpec is what differs between a freshly-spawned and a rehydrated child.
type childSpec struct {
	taskId       string
	description  string
	agentType    string // subagent_type name ("" for the default); the subagent hooks' matcher value
	model        string
	effort       string
	allocation   *string // An explicit empty allocation must not pick up the parent's new one.
	forkedSkill  string
	remote       bool
	workspace    string
	mode         permissions.Mode
	ceiling      permissions.Mode // most authority this child may reach; it tracks the parent below that
	only, deny   []string
	maxTurns     int
	stallTimeout time.Duration
	disableTools bool
	color        string
	sessionId    string
	epoch        int // the subagent epoch this child belongs to; a stale one's results are dropped
	mcpServers   map[string]settings.MCPServerConfig
	agentSource  string
	isolated     bool // runs in a worktree of its own
}

// mcpConfigPaths names agentSource, the agent definition, for each of its servers.
func (spec childSpec) mcpConfigPaths() map[string]string {
	files := make(map[string]string, len(spec.mcpServers))
	for name := range spec.mcpServers {
		files[name] = spec.agentSource
	}
	return files
}

// newChildAgent builds a subagent wired to report to the session root. Shared
// MCP tool adapters are safe across parallel children: the SDK's jsonrpc2
// connection multiplexes concurrent calls.
func (a *Agent) newChildAgent(root *Agent, spec childSpec) *Agent {
	mutationsSeen := root.skillMutations.Load()
	skills, commands, diagnostics := a.skillStateSnapshot()
	disableTools := a.NoToolsMode() || spec.disableTools
	if disableTools {
		// Its inline servers only serve tools it can never call.
		spec.mcpServers = nil
	}
	allocation := a.Allocation()
	if spec.allocation != nil {
		allocation = *spec.allocation
	}
	var child *Agent
	child = NewAgent(AgentConfig{
		Client:                 a.currentClient(),
		Model:                  spec.model,
		ClaudeAccount:          a.ClaudeAccount(),
		AntigravityAccount:     a.AntigravityAccount(),
		ClaudeModels:           a.claudeModels,
		ClaudeUsage:            a.claudeUsage,
		AntigravityUsage:       a.antigravityUsage,
		Effort:                 cmp.Or(spec.effort, a.Effort()),
		Allocation:             allocation,
		Workspace:              spec.workspace,
		Mode:                   spec.mode,
		DisableTools:           disableTools,
		AddDirs:                a.AddedDirs(),
		Notebook:               a.notebook,
		approvedReadDirs:       root.approvedReadDirs,
		sharedBaseline:         root.repositoryBaseline(),
		spawnIsolation:         a.isolation(),
		isolatedChild:          spec.isolated,
		CompactAt:              a.compactAt,
		AutoCompactWindow:      a.AutoCompactWindow(),
		MaxTurnTokens:          a.maxTurnTokens,
		SubagentDepth:          a.depth + 1,
		MaxSubagentDepth:       a.childDepthLimit(spec),
		SubagentMaxTurns:       a.subagentMaxTurns,
		SubagentTimeoutMinutes: a.subagentTimeoutMinutes,
		Agents:                 a.agents,
		OnlyTools:              spec.only,
		DenyTools:              spec.deny,
		MaxTurns:               spec.maxTurns,
		StallTimeout:           spec.stallTimeout,
		Color:                  agentColorOrAuto(spec.color, spec.taskId),
		CustomCommands:         commands,
		Skills:                 skills,
		SkillDiagnostics:       diagnostics,
		DefsWorkspace:          a.defsWorkspaceSnapshot(),
		DisableSkillShell:      a.disableSkillShell,
		SessionId:              spec.sessionId,
		MCPServers:             spec.mcpServers,
		MCPConfigPaths:         spec.mcpConfigPaths(),
		SendToMain: func(msg string) bool {
			return root.queueSubagentMessage(spec.taskId, spec.description, msg, spec.epoch, child.engine.RemoteTurn())
		},
	})
	// The child resolves its mode from this agent at decision time, so a
	// session-wide change (shift+tab) reaches it mid-flight — widening up to
	// its ceiling, and narrowing immediately.
	child.engine.Follow(a.engine, spec.ceiling)
	// A child of a remote turn pins the remote ceiling for its own lifetime: a
	// detached one outlives the turn, and the parent's flag moves with the next.
	child.spawnedRemotely = spec.remote
	child.engine.SetRemoteTurn(spec.remote)
	child.parentRoot = root
	child.skillMutationSeen = mutationsSeen
	// A detached child's turn runs on its own goroutine; uncontained, its
	// panic would end the daemon just as the root's would.
	child.onTurnPanic = root.onTurnPanic
	child.taskId = spec.taskId
	child.agentType = spec.agentType
	child.agentSource = spec.agentSource
	// Children share the session's hook engine: their tool calls fire
	// Pre/PostToolUse and their turn ends fire SubagentStop, never Stop.
	child.AttachHooks(child.checkerHooks(root.hooks))
	// The spawner owns this child: only it may resume the child by task_id, so a
	// restricted sibling cannot drive a more-privileged one through the flat root
	// registry.
	child.spawnedBy = a
	child.forkedSkill = spec.forkedSkill
	child.uiSend = root.uiSend
	child.logCtx = root.logCtx
	child.usage.SetRollup(a.usage)
	a.shareModelMetadata(child)
	return child
}

// runChildTurn runs one delegated turn on a child inside its turn queue,
// wiring progress emission, guaranteeing the started block always ends (even
// when the turn panics), and scanning the report. setup, if set, runs after
// the turn window is acquired — the safe point to mutate a shared child.
func runChildTurn(root, child *Agent, childCtx context.Context, req SubagentRequest, marker string, setup func()) (string, error) {
	toolUses := 0
	var partial strings.Builder
	ended := false
	emitEnd := func(isError bool, failure error) {
		if ended {
			return
		}
		ended = true
		summary := fmt.Sprintf("%d tool uses · %s", toolUses, child.usage.StatusLine())
		if reason := subagentFailureReason(failure, child.stallTimeout); reason != "" {
			summary = reason + " · " + summary
		}
		interrupted := errors.Is(failure, context.Canceled)
		root.endSubagentRun(req.ID, endedAs(isError, interrupted))
		root.emitSubagent(AgentStreamEvent{
			Type:        "subagent_end",
			ID:          req.ID,
			CallID:      req.callID,
			Result:      summary,
			IsError:     isError,
			Interrupted: interrupted,
		})
	}
	defer func() { emitEnd(true, nil) }()

	// The turn waiting on this one goes on after it, even once this one's own watchdog cuts it off. Held before the
	// queue, where this one can wait behind a turn the user prompted.
	defer holdStall(childCtx)()
	prev, release := child.beginTurn()
	if req.resumeWait != nil {
		child.betweenTaskTurns.Store(false)
	}
	if prev != nil {
		<-prev
	}
	defer release()
	defer child.hibernate()
	defer child.taskHasOutput.Store(false)
	child.engine.SetRemoteTurn(child.spawnedRemotely || req.remote)
	defer func() {
		if req.resultRemote != nil {
			*req.resultRemote = child.engine.RemoteTurn()
		}
		child.engine.SetRemoteTurn(child.spawnedRemotely)
	}()
	childCtx, _ = child.withTurnWork(childCtx)
	touch := func() {}
	if child.stallTimeout > 0 {
		var stop func()
		childCtx, touch, stop = withStallTimeout(childCtx, child.stallTimeout)
		defer stop()
	}
	// The turn's context dies with this call, and a confirm forwarder armed on
	// a dead context denies everything instantly. Re-arm on a long-lived
	// context — still inside the turn window, so it cannot stomp a queued
	// turn's own arming — and via defer so a panicking turn re-arms too.
	defer func() {
		child.SetInteractiveCallbacks(root.subagentConfirmFunc(context.WithoutCancel(childCtx), req, child), nil, nil)
	}()
	// On the turn's own context, so a prompt holds its stall watchdog and is withdrawn with it.
	child.SetInteractiveCallbacks(root.subagentConfirmFunc(childCtx, req, child), nil, nil)
	if setup != nil {
		setup()
	}
	hasReport := false
	// Every callback touches the stall watchdog. OnStreamProgress is the one
	// that matters: it fires for events that render nothing, so a request
	// streaming only reasoning or tool-call arguments still counts as working.
	child.SetCallbacks(AgentCallbacks{
		OnContent: func(chunk string) {
			touch()
			partial.WriteString(chunk)
			if strings.TrimSpace(chunk) != "" {
				child.taskHasOutput.Store(true)
			}
		},
		OnNotice: func(notice string) {
			touch()
			root.emitSubagent(AgentStreamEvent{Type: "subagent_action", ID: req.ID, CallID: req.callID, Content: strings.TrimSpace(notice)})
		},
		OnRetract: func(streamed string) bool {
			touch()
			if kept, ok := strings.CutSuffix(partial.String(), streamed); ok {
				partial.Reset()
				partial.WriteString(kept)
				child.taskHasOutput.Store(hasReport || strings.TrimSpace(kept) != "")
			}
			return true
		},
		OnToolStart: func(name, args, _ string) {
			touch()
			// Tool narration is in the transcript, not the final report.
			child.taskHasOutput.Store(hasReport)
			toolUses++
			root.emitSubagent(AgentStreamEvent{Type: "subagent_action", ID: req.ID, CallID: req.callID, Content: name, Args: args})
		},
		OnToolEnd:        func(_, _, _, _ string, _ bool) { touch() },
		OnStreamProgress: touch,
	})
	prompt := mainAuthoredPrompt(marker, req)
	refText := cmp.Or(req.refText, prompt)
	turnCtx := childCtx
	if req.resumeWait != nil {
		prompt, refText = "", ""
		turnCtx = withResumedWait(childCtx, *req.resumeWait)
	}
	if child.unreadTask != "" {
		prompt, refText = child.unreadTask+"\n\n"+prompt, child.unreadRefText+"\n\n"+refText
	}
	content, err := child.RunTurn(withRefText(turnCtx, prompt, refText), prompt)
	child.unreadTask, child.unreadRefText = "", ""
	unread := err != nil && child.promptDropped
	if unread {
		child.unreadTask, child.unreadRefText = prompt, refText
	}
	// Direction queued mid-turn is only drained at a turn boundary, so a turn
	// that ended text-only would strand it forever — a finished child runs no
	// further turn. Continue on the empty prompt until the child has consumed
	// them; each continuation drains before it responds, so this terminates.
	for err == nil && !child.turnHitLimit && child.hasPendingNotes() {
		hasReport = strings.TrimSpace(content) != ""
		if hasReport {
			child.taskHasOutput.Store(true)
		}
		var more string
		more, err = child.RunTurn(childCtx, "")
		if s := strings.TrimSpace(more); s != "" {
			if !hasReport {
				content = more
			} else {
				content += "\n\n" + more
			}
		}
	}

	err = stallError(childCtx, err, child.stallTimeout)
	if err != nil && childCtx.Err() != nil && !child.promptDropped {
		switch {
		case errors.Is(childCtx.Err(), context.DeadlineExceeded):
			child.recordInterruptionReason("because its deadline expired", "")
		case !endedByUserStop(childCtx):
			child.recordInterruptionReason("because the task stopped making progress", "")
		default:
			child.recordInterruptionForTurn(childCtx, "")
		}
	}
	content, err = preservePartialOutput(childCtx, content, err, &partial, req.Background)
	if errors.Is(err, context.Canceled) && strings.TrimSpace(partial.String()) != "" {
		// Cancellation keeps its error (the caller decides whether a stop was
		// the user's or the whole turn's), but the streamed work is carried
		// alongside it so a stopped child's findings aren't discarded.
		content = partial.String()
	}
	if strings.TrimSpace(content) != "" {
		content = scanSubagentReport(content)
	}
	// A wait moved to the next daemon goes on there, so the run here ends without failing.
	_, handedOff := errors.AsType[*waitHandoff](err)
	if handedOff {
		child.betweenTaskTurns.Store(true)
	}
	emitEnd(err != nil && !handedOff, err)
	if unread && err != nil {
		err = unreadTaskError{err}
	}
	return content, err
}

// unreadTaskError is a subagent's failure before its model read the task, which its next follow-up sends again.
type unreadTaskError struct{ error }

func (e unreadTaskError) Unwrap() error { return e.error }

// subagentFailureReason renders the error that ended a child's turn as a short
// single-line reason for its Failed row, which is the only failure surface the
// user sees without the model relaying it. Cancellation returns "": a stop is
// the user's own action, and the interrupt paths already label the block.
func subagentFailureReason(err error, timeout time.Duration) string {
	if err == nil || errors.Is(err, context.Canceled) {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		if timeout > 0 {
			return "timed out after " + timeout.String()
		}
		return "timed out"
	}
	return textutil.Clip(strings.Join(strings.Fields(err.Error()), " "), 160)
}

func (a *Agent) replaceSubagentCancel(id string, cancel context.CancelFunc) {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	a.replaceSubagentCancelLocked(id, cancel)
}

func (a *Agent) replaceSubagentCancelLocked(id string, cancel context.CancelFunc) {
	if a.subagentCancels == nil {
		a.subagentCancels = map[string]context.CancelFunc{}
	}
	a.subagentCancels[id] = cancel
}

// registerBackgroundRun counts a background task until its outcome queues, and makes it stoppable before its child registers.
func (a *Agent) registerBackgroundRun(id string, cancel context.CancelFunc, epoch int) {
	a.subagentsMu.Lock()
	if epoch != a.subagentEpoch {
		a.subagentsMu.Unlock()
		cancel()
		return
	}
	defer a.subagentsMu.Unlock()
	if a.backgroundRuns == nil {
		a.backgroundRuns = map[string]bool{}
	}
	a.backgroundRuns[id] = true
	if a.subagentCancels == nil {
		a.subagentCancels = map[string]context.CancelFunc{}
	}
	// A resumed child may still hold its running turn's cancel; chain rather than replace so a stop reaches both.
	if prev := a.subagentCancels[id]; prev != nil {
		a.subagentCancels[id] = func() { prev(); cancel() }
		return
	}
	a.subagentCancels[id] = cancel
}

// dropCancelIfUnregistered forgets a finished spawn's cancel when its child
// never made the registry (failed validation or a cleared session), so the
// registry holds no cancels for children that don't exist.
func (a *Agent) dropCancelIfUnregistered(id string) {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	if a.subagents[id] == nil {
		delete(a.subagentCancels, id)
	}
}

// runSubagentBlocking builds a child sharing the parent's configuration, runs
// the delegated task, and keeps the child registered for later viewing and
// follow-ups.
func (a *Agent) runSubagentBlocking(ctx context.Context, req SubagentRequest) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root := a.subagentRoot()
	epoch := req.epoch

	// Resolve and validate the request before taking a concurrency slot or
	// consuming the session's spawn budget: a mistyped subagent_type must not
	// wait behind running tasks or erode the budget without launching anything.
	mode := a.engine.Mode()
	model := a.Model()
	var def agentdef.Def
	var clampNote string
	isFork := req.Type == "fork"
	if isFork && a.isFork {
		return "", errors.New("a fork cannot spawn another fork")
	}
	if !isFork {
		// A fork continues this conversation, so it stays on the session's
		// model; only fresh delegated work takes the subagent default.
		if m := root.SubagentModel(); m != "" {
			model = m
		}
	}
	if req.Type != "" && !isFork {
		e, known := a.agents.lookup(req.Type)
		if !known {
			return "", fmt.Errorf("unknown subagent_type %q; %s", req.Type, availableSubagentTypes(a.agents.typeNames()))
		}
		if e.pending {
			return "", fmt.Errorf("agent type %q changed before it started, so it needs approval again", req.Type)
		}
		def = e.def
		// An unparseable mode must not silently fall back to the session's full
		// authority: a definition written to restrict its child fails loudly.
		if _, ok := permissions.ParseMode(def.PermissionMode); !ok && def.PermissionMode != "" {
			return "", fmt.Errorf("agent type %q has invalid permissionMode %q; must be: read-only, accept-edits, auto, bypass-permissions, plan", req.Type, def.PermissionMode)
		}
		// Same for isolation: a typo'd value must not silently run the child
		// in the shared tree its author believed was sandboxed.
		if def.Isolation != "" && def.Isolation != "worktree" {
			return "", fmt.Errorf("agent type %q has invalid isolation %q; must be: worktree", req.Type, def.Isolation)
		}
		mode, clampNote = clampChildMode(mode, def)
		if def.Model != "" {
			model = def.Model
		}
	}
	if req.Model != "" {
		model = req.Model
	}
	model, err := replaceAntigravityOldDefault(ctx, a.currentClient(), a.AntigravityAccount(), model)
	if err != nil {
		return "", err
	}
	effort := serverapi.ModelEffort(req.Effort, a.effortsFor(model))
	childOnly, childDeny, err := childToolScope(a.onlyTools, a.denyTools, def.Tools, def.Disallowed)
	if err != nil {
		return "", fmt.Errorf("subagent_type %q is unusable from this agent: %w", req.Type, err)
	}
	inlineMCP, mcpSkipNote := resolveAgentMCPServers(root.hasMCPServer, def.MCPServers)
	if err := requireOfferedModel(ctx, a.currentClient(), model, a.AntigravityAccount()); err != nil {
		return "", err
	}

	// Nested (inline) spawns ride the parent's slot: the parent blocks for the
	// child's whole run, so taking a second slot from the shared root pool
	// could deadlock once enough parents wait on children that can never
	// acquire.
	if a.depth == 0 {
		root.subagentsMu.Lock()
		slots := root.subagentSlots
		root.subagentsMu.Unlock()
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		defer func() { <-slots }()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := root.reserveSubagentSlot(epoch); err != nil {
		return "", err
	}

	workspace := a.cwd()
	ceiling := childModeCeiling(def)
	var isolated *subagentWorktree
	var isolationNote string
	if def.Isolation == "worktree" {
		wt, err := a.addIsolationWorktree(ctx, req.ID)
		if err != nil {
			// Isolation was requested but couldn't be provided; running at the
			// definition's authority against the real tree would void the sandbox.
			// Fail safe to read-only — both mode and ceiling, since Engine.Mode()
			// is bounded by the ceiling — matching the revive path.
			mode = clampMode(mode, permissions.ModeReadOnly)
			ceiling = permissions.ModeReadOnly
			isolationNote = "worktree isolation unavailable (" + err.Error() + "); running read-only in the shared workspace"
		} else {
			workspace = wt.workspace
			isolated = &wt
			if !wt.hook {
				root.trackSubagentWorktree(req.ID, wt)
			}
			isolationNote = "isolated worktree " + wt.dir
		}
	}

	// Children persist alongside the parent session (layout:
	// <parent>/subagents/agent-<task>.jsonl) so resuming the session later
	// revives them where they left off.
	var childSessionId string
	if req.rootSessionId != "" {
		childSessionId = SubagentSessionId(req.rootSessionId, req.ID)
	}
	child := a.newChildAgent(root, childSpec{
		taskId:       req.ID,
		description:  req.Description,
		agentType:    req.Type,
		model:        model,
		effort:       effort,
		forkedSkill:  forkedSkillName(req),
		remote:       req.remote,
		workspace:    workspace,
		mode:         mode,
		ceiling:      ceiling,
		only:         childOnly,
		deny:         childDeny,
		maxTurns:     effectiveSubagentMaxTurns(a.subagentMaxTurns, def.MaxTurns),
		stallTimeout: effectiveSubagentTimeout(a.subagentTimeoutMinutes, def.TimeoutMinutes),
		color:        def.Color,
		sessionId:    childSessionId,
		epoch:        epoch,
		mcpServers:   inlineMCP,
		agentSource:  def.Source,
		isolated:     isolated != nil,
	})
	child.rootSessionId = req.rootSessionId
	if childSessionId != "" {
		child.session = &Session{UsageVersion: 1, Id: childSessionId, Description: req.Description, AgentType: req.Type, Depth: a.depth + 1, HookIsolation: isolated != nil && isolated.hook}
	}

	childCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Rebuilds the child's registry, picking up the inherited MCP tools too.
	child.SetInteractiveCallbacks(a.subagentConfirmFunc(childCtx, req, child), nil, nil)
	mcpNote, _ := child.connectOwnMCP(childCtx)
	// Tool names are never validated against the registry, so a definition
	// whose allowlist is all typos (or another vendor's names) would otherwise
	// launch a toolless child that fabricates a report having read nothing.
	if len(childOnly) > 0 && len(child.Tools().Definitions()) == 0 {
		_ = child.closeOwnMCP()
		if isolated != nil {
			removeSubagentWorktreeIfClean(ctx, a.workspace, *isolated, a.unacceptedRepositoryChange)
			root.untrackSubagentWorktree(req.ID)
		}
		return "", fmt.Errorf("agent type %q tools (%s) match no tools available in this session; fix the names in its definition", req.Type, strings.Join(childOnly, ", "))
	}
	sys, preloadNote := child.applyChildFraming(ctx, workspace, mode, isolated != nil, isFork, def)
	child.SetSystemPrompt(sys)
	if isFork {
		// Seed the fork with this conversation's history under its own system
		// prompt; pairing repair drops the in-flight tool_calls (including the
		// Task call spawning this fork) so the copied request is well-formed.
		child.isFork = true
		seed := req.forkHistory
		if seed == nil {
			seed = a.snapshotMessages()
		}
		history := sanitizeForkSeed(dropLeadingSystem(repairToolCallPairing(seed)))
		child.messagesMu.Lock()
		child.messages = append(child.messages[:1:1], history...)
		child.messagesMu.Unlock()
		// The inherited history goes into the fork's own file too, so
		// hibernation and post-restart revival see the whole conversation, not
		// just the fork turn onward.
		if childSessionId != "" {
			child.ensureSessionHeader()
			_ = AppendMessagesBulk(childSessionId, history)
			spawner := req.rootSessionId
			if a.parentRoot != nil {
				spawner = a.SessionId()
			}
			copyRefusedImages(spawner, childSessionId)
		}
	}

	if !root.registerSubagent(ctx, req.ID, child, cancel, epoch) {
		_ = child.closeOwnMCP()
		if isolated != nil {
			removeSubagentWorktreeIfClean(ctx, a.workspace, *isolated, a.unacceptedRepositoryChange)
			root.untrackSubagentWorktree(req.ID)
		}
		return "", fmt.Errorf("session was cleared before subagent %s started", req.ID)
	}

	root.beginSubagentRun(req.ID)
	root.emitSubagent(AgentStreamEvent{Type: "subagent_start", ID: req.ID, CallID: req.callID, Name: req.Description, Args: req.Prompt, Background: req.Background, Color: child.agentColor, AgentType: req.Type})
	// SubagentStart is non-blocking: it cannot stop the spawn.
	child.hooks.DispatchAsync(hooks.SubagentStart, hooks.SubagentStartInput(req.ID, req.Type, req.Description))
	for _, note := range []string{clampNote, isolationNote, preloadNote, mcpSkipNote, mcpNote} {
		if note != "" {
			root.emitSubagent(AgentStreamEvent{Type: "subagent_action", ID: req.ID, CallID: req.callID, Content: note})
		}
	}
	child.engine.AddSkillAllowedTools(req.SkillAllowedTools)
	if req.skillActivation != nil {
		child.skillRuntime.activate(*req.skillActivation, false, false)
	}
	content, err := runChildTurn(root, child, childCtx, req, taskFromMainMarker, nil)
	if stopped, ok := stoppedChildResult(ctx, req, content, err); ok {
		return stopped, nil
	}
	if err == nil {
		if isolated != nil {
			content += "\n\n[ran in isolated worktree " + isolated.dir + "; changes there are not in the shared tree]"
		} else if def.Isolation == "worktree" {
			// The spawner reasons as if isolated types are sandboxed; the read-only
			// fallback means it made no edits, so say so rather than imply changes
			// landed in the shared tree.
			content += "\n\n[" + isolationNote + "]"
		}
	}
	return content, err
}

// sanitizeForkSeed makes a copied conversation openable as a fresh context.
// Pairing repair empties the spawning turn's unanswered tool_calls but keeps
// the message, leaving a contentless assistant turn that providers reject, and
// cached Responses items belong to the parent's still-running turn — replaying
// either as the first request is a 400.
func sanitizeForkSeed(msgs []parallelworks.ChatMessage) []parallelworks.ChatMessage {
	out := inference.WithoutResponsesOutput(msgs)
	for len(out) > 0 {
		last := out[len(out)-1]
		if last.Role != "assistant" || len(last.ToolCalls) > 0 || strings.TrimSpace(chatcontent.Text(last.Content)) != "" {
			break
		}
		out = out[:len(out)-1]
	}
	return out
}

// rehydrateSubagents revives the persisted children of the just-adopted
// session: each transcript under its subagents directory becomes a live idle
// child again — resumable via task_id and promptable from the switcher — with
// its conversation intact. Runs on the session root only.
func (a *Agent) rehydrateSubagents(ctx context.Context, waits ...handedOffTaskWait) {
	if a.parentRoot != nil || a.sessionId == "" {
		return
	}
	waiting := make(map[string]handedOffTaskWait, len(waits))
	for _, wait := range waits {
		waiting[wait.Task] = wait
	}
	epoch := a.currentSubagentEpoch()
	var usageSessions []*Session
	for _, taskId := range ListSubagentSessionIds(a.sessionId) {
		// Claim the id from the filename even for a transcript we skip below (an
		// empty/header-only fork whose first call failed): otherwise a later spawn
		// re-mints it, writes into the stale file, and revives under the stale
		// header's wider authority.
		bumpSubagentSeq(taskId)
		childId := SubagentSessionId(a.sessionId, taskId)
		hdr, msgs, _, err := LoadSession(childId)
		if err != nil {
			continue
		}
		usageSessions = append(usageSessions, hdr)
		a.usage.restoreUsage(hdr, false)
		if len(msgs) == 0 {
			continue
		}

		wait, handedOff := waiting[taskId]
		if handedOff && wait.BuiltInType != hdr.AgentType {
			continue // An unverified type must not auto-resume; report errTaskWaitLost instead.
		}
		var def agentdef.Def
		lostDef := false
		if hdr.AgentType != "" && hdr.AgentType != "fork" {
			if handedOff {
				// The successor's catalog may shadow the running built-in with a broader definition.
				var ok bool
				if def, ok = agentdef.BuiltIn()[hdr.AgentType]; !ok {
					continue
				}
			} else if e, ok := a.agents.lookup(hdr.AgentType); ok && !e.pending {
				def = e.def
			} else {
				lostDef = true
			}
		}
		mode, _ := clampChildMode(a.engine.Mode(), def)
		ceiling := childModeCeiling(def)
		if lostDef || hdr.Depth > 1 {
			// A missing or pending definition and a nested child's absent parent both leave its scope unknown.
			mode = clampMode(mode, permissions.ModeReadOnly)
			ceiling = permissions.ModeReadOnly
			lostDef = true
		}
		workspace := a.cwd()
		isolated := false
		// Only a path with our temp-worktree layout may be revived as isolated:
		// a non-isolated child persists the workspace it ran in, so resuming its
		// session from anywhere else would otherwise re-track a real checkout for
		// reaping and hand the child write authority over it.
		if hdr.Workspace != "" && hdr.Workspace != workspace && (isSubagentWorktreePath(hdr.Workspace) || hdr.HookIsolation) {
			// A dirty isolated worktree survives session close; keep the child
			// in it when it still exists so its uncommitted work stays reachable.
			if st, err := os.Stat(hdr.Workspace); err == nil && st.IsDir() {
				workspace = hdr.Workspace
				isolated = true
				// Re-track it so /clear can reap it once it holds no work. dir is
				// the checkout root (hdr.Workspace may be a subpath of it), and
				// startHead is where a new one would start: reading the
				// worktree's own HEAD would defeat the advanced-commits check
				// and delete a worktree carrying the child's commits. One a
				// hook made is the user's to remove.
				if !hdr.HookIsolation {
					a.trackSubagentWorktree(taskId, subagentWorktree{dir: subagentWorktreeRoot(hdr.Workspace), workspace: hdr.Workspace, startHead: isolationStart(ctx, a.cwd())})
				}
			}
		}
		if def.Isolation == "worktree" && !isolated {
			// The definition demanded an isolated worktree but none survived to
			// revive into; running in the real tree would void the sandbox, so
			// fail safe to read-only, which already blocks writes to it. The
			// definition is known here, so its real tool scope stands — unlike the
			// lost-definition case, don't also strip capability tools (that could
			// leave an orchestrator type with none).
			mode = clampMode(mode, permissions.ModeReadOnly)
			ceiling = permissions.ModeReadOnly
		}
		// A follow-up can change model and hit a wait before its next header save.
		model := cmp.Or(wait.Model, hdr.Model)
		if model == "" {
			model = a.Model()
			if m := a.SubagentModel(); m != "" && hdr.AgentType != "fork" {
				model = m
			}
		}
		if started, err := replaceAntigravityOldDefault(ctx, a.currentClient(), a.AntigravityAccount(), model); err == nil {
			model = started
		}
		revivedOnly, revivedDeny, scopeErr := childToolScope(a.onlyTools, a.denyTools, def.Tools, def.Disallowed)
		if scopeErr != nil {
			// Keep the conversation available without granting the parent's tools.
			revivedOnly, revivedDeny = a.onlyTools, a.denyTools
		}
		if lostDef {
			// Read-only still permits Task/WebFetch/SendMessage, so with the
			// definition's real tool scope unknown, deny the capability-granting
			// tools too rather than reviving a child able to spawn subagents or
			// reach the network its definition may have withheld.
			for _, t := range []string{"Task", "WebFetch", "SendMessage"} {
				if !slices.Contains(revivedDeny, t) {
					revivedDeny = append(revivedDeny, t)
				}
			}
		}
		inlineMCP, _ := resolveAgentMCPServers(a.hasMCPServer, def.MCPServers)
		// Restore the task's origin before framing: a preloaded skill can run shell commands.
		child := a.newChildAgent(a, childSpec{
			taskId:       taskId,
			description:  hdr.Description,
			agentType:    hdr.AgentType,
			effort:       wait.Effort,
			allocation:   wait.Allocation,
			remote:       wait.Remote || a.engine.RemoteTurn(),
			model:        model,
			workspace:    workspace,
			mode:         mode,
			ceiling:      ceiling,
			only:         revivedOnly,
			deny:         revivedDeny,
			maxTurns:     effectiveSubagentMaxTurns(a.subagentMaxTurns, def.MaxTurns),
			stallTimeout: effectiveSubagentTimeout(a.subagentTimeoutMinutes, def.TimeoutMinutes),
			disableTools: scopeErr != nil,
			color:        def.Color,
			sessionId:    childId,
			epoch:        epoch,
			mcpServers:   inlineMCP,
			agentSource:  def.Source,
			isolated:     isolated,
		})
		child.isFork = hdr.AgentType == "fork"
		child.rootSessionId = a.sessionId
		req := SubagentRequest{ID: taskId, Description: hdr.Description, Type: hdr.AgentType}
		child.SetInteractiveCallbacks(a.subagentConfirmFunc(ctx, req, child), nil, nil)
		child.restoreWorktree(ctx, hdr.Worktree)

		sys, _ := child.applyChildFraming(ctx, child.cwd(), mode, isolated, hdr.AgentType == "fork", def)
		// Revive as a hibernated shell: the transcript stays on disk until the
		// child is viewed or prompted, so resuming a many-children session is
		// cheap on memory.
		child.messagesMu.Lock()
		child.messages = []parallelworks.ChatMessage{{Role: "system", Content: sys}}
		if wait.Model != "" && wait.Model != hdr.Model {
			// Don't reload the previous model's cached output or runtime after SetModel dropped them.
			child.messages = append(child.messages, inference.WithoutResponsesOutput(dropLeadingSystem(msgs))...)
			if backends.ForModel(hdr.Model).Name() != backends.ForModel(wait.Model).Name() {
				hdr.clearClaudeRuntime()
			}
		} else {
			child.hibernated = true
		}
		child.messagesMu.Unlock()
		child.usage.restoreUsage(hdr, true)
		child.SeedSessionHeader(hdr)
		child.restoreDecisions(hdr)
		if a.registerSubagent(ctx, taskId, child, func() {}, epoch) && hdr.Dismissed {
			a.subagentsMu.Lock()
			if a.subagentDismissed == nil {
				a.subagentDismissed = map[string]bool{}
			}
			a.subagentDismissed[taskId] = true
			a.subagentsMu.Unlock()
		}
	}
	a.restoreSubagentStarts(usageSessions, epoch)
	// Restored agents are flattened for permissions; historical usage keeps its original ancestry.
	trackers := map[string]*UsageTracker{}
	for _, child := range a.liveSubagents() {
		trackers[child.sessionId] = child.usage
	}
	for _, session := range usageSessions {
		for _, record := range session.usageRecords {
			for _, ancestor := range record.Ancestors {
				if tracker := trackers[ancestor]; tracker != nil && ancestor != session.Id {
					tracker.mu.Lock()
					tracker.addRecord(record, false, false)
					tracker.mu.Unlock()
				}
			}
		}
	}
}

// registerSubagent adds a child to the registry, unless the registry was
// cleared (epoch advanced) since the caller snapshotted it — a background
// spawn's slow startup (worktree add, agent construction) must not re-insert a
// child into a conversation that /clear or /resume already abandoned.
func (a *Agent) registerSubagent(ctx context.Context, id string, child *Agent, cancel context.CancelFunc, epoch int) bool {
	a.skillMutationMu.Lock()
	defer a.skillMutationMu.Unlock()
	a.subagentsMu.Lock()
	if epoch != a.subagentEpoch {
		a.subagentsMu.Unlock()
		return false
	}
	if a.subagents == nil {
		a.subagents = map[string]*Agent{}
	}
	if a.subagentCancels == nil {
		a.subagentCancels = map[string]context.CancelFunc{}
	}
	a.subagents[id] = child
	// A spawn's eager cancel, or one send now registered after moving it, must still reach the spawn's own context.
	if prev := a.subagentCancels[id]; prev != nil {
		own := cancel
		cancel = func() { prev(); own() }
	}
	a.subagentCancels[id] = cancel
	// Sync the client the child copied at construction: a mid-construction /auth
	// re-auth may have swapped the root's client after this child read it, and
	// (holding subagentsMu across finishReauthentication's swap) registration is
	// the point where a newly-built child rejoins the live credential.
	a.clientMu.Lock()
	cl := a.client
	a.clientMu.Unlock()
	child.clientMu.Lock()
	child.client = cl
	child.clientMu.Unlock()
	a.subagentsMu.Unlock()

	a.syncSkillStateTo(child)
	if child.engine != nil && child.skillRuntime != nil {
		if child.skillMutationSeen != a.skillMutations.Load() {
			child.refreshPreloadedSkills(ctx, "")
		}
		child.rebuildTools()
		child.rebuildSystemPrompt(ctx)
	}
	return true
}

func (a *Agent) currentSubagentEpoch() int {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	return a.subagentEpoch
}

func clampMode(parent, requested permissions.Mode) permissions.Mode {
	return permissions.Clamp(requested, parent)
}

// childModeCeiling is the most authority a child may ever reach: the mode its
// definition asked for, or unbounded so it simply tracks the session. An
// unparseable mode fails safe to read-only rather than the session's full
// authority (fresh spawns are rejected earlier; this guards the revive path).
func childModeCeiling(def agentdef.Def) permissions.Mode {
	if def.PermissionMode == "" {
		return permissions.ModeBypass
	}
	if requested, ok := permissions.ParseMode(def.PermissionMode); ok {
		return requested
	}
	return permissions.ModeReadOnly
}

// subagentConfirmFunc asks the daemon out-of-band; a read-directory approval goes to the session root so siblings share it, while write approvals stay with the child.
func (a *Agent) subagentConfirmFunc(childCtx context.Context, req SubagentRequest, child *Agent) ConfirmFunc {
	confirm := func(ctx context.Context, tool, command, reason string) ConfirmResult {
		if a.uiSend == nil {
			return ConfirmResult{Unattended: true}
		}
		defer holdStall(childCtx)()
		resp, taken := make(chan ConfirmResult, 1), make(chan struct{})
		delivered := a.uiSend(confirmRequestMsg{
			Tool:    tool,
			Command: command,
			Reason:  reason,
			Agent:   req.Description,
			Session: req.ID,
			Mode:    child.PermissionModeString(),
			CallId:  toolCallID(ctx),
			Result:  resp,
			Done:    childCtx.Done(),
			Taken:   taken,
		})
		if !delivered {
			return ConfirmResult{Unattended: true}
		}
		var r ConfirmResult
		select {
		case r = <-resp:
		case <-childCtx.Done():
			r = answerOnceStopped(resp, taken)
		}
		if r.Unattended {
			return r
		}
		if r.withdrawn {
			if r.stopped == "" {
				r.stopped = turnStopped(childCtx).stopped
			}
			child.recordDecision(ctx, stoppedDecision(command))
			return r
		}
		if r.Allowed && r.AllowDir {
			approver := child
			if _, kind, ok := parseFileConfirm(command, reason); ok && kind == accessRead {
				approver = a.subagentRoot()
			}
			approver.ApprovePathsFromCommand(command, reason)
		}
		saved := child.approveRules(childCtx, command, reason, r)
		child.recordDecision(ctx, personDecision(command, r, saved))
		return r
	}
	return confirm
}

func (a *Agent) reserveSubagentSlot(epoch int) error {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	if epoch != a.subagentEpoch {
		return errors.New("session was cleared before subagent started")
	}
	// Wall time, since the monotonic clock can stop while the computer sleeps.
	now := time.Now().Round(0)
	a.subagentStarts = slices.DeleteFunc(a.subagentStarts, func(start time.Time) bool { return now.Sub(start) >= subagentLimitWindow })
	limit := a.subagentDailyLimitLocked()
	if over := len(a.subagentStarts) - limit; over >= 0 {
		return subagentLimitError{limit: limit, wait: a.subagentStarts[over].Add(subagentLimitWindow).Sub(now)}
	}
	a.subagentStarts = append(a.subagentStarts, now)
	return nil
}

// subagentLimitError refuses a subagent before it starts, so it leaves none to resume.
type subagentLimitError struct {
	limit int
	wait  time.Duration
}

func (e subagentLimitError) Error() string {
	return fmt.Sprintf("subagent limit reached (%d in 24 hours), so this one did not start; this session can start another in %s. Until then, give follow-up work to a subagent that already ran, or do the remaining work directly in this conversation. The user can raise the limit with \"Subagent daily limit\" in /settings", e.limit, serverapi.FormatUsageWait(e.wait))
}

// restoreSubagentStarts counts a resumed session's saved children toward its limit from when each started.
func (a *Agent) restoreSubagentStarts(children []*Session, epoch int) {
	starts := make([]time.Time, 0, len(children))
	for _, child := range children {
		starts = append(starts, child.CreatedAt)
	}
	slices.SortFunc(starts, time.Time.Compare)
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	if epoch == a.subagentEpoch && len(starts) > len(a.subagentStarts) {
		a.subagentStarts = starts
	}
}

func (a *Agent) subagentDailyLimitLocked() int {
	if a.subagentDailyLimit <= 0 {
		return defaultSubagentDailyLimit
	}
	return a.subagentDailyLimit
}

// shareModelMetadata seeds a child with the parent's already-fetched model
// catalog and pricing so each spawn doesn't re-fetch them.
func (a *Agent) shareModelMetadata(child *Agent) {
	// Metadata for a local provider cannot resolve another provider's model.
	parentModel, childModel := a.Model(), child.Model()
	if inference.IsModel(parentModel) && !inference.IsModel(childModel) ||
		runsOnClaudeCode(parentModel) && !runsOnClaudeCode(childModel) ||
		runsOnAntigravity(parentModel) && !runsOnAntigravity(childModel) {
		return
	}
	a.modelMetadataMu.RLock()
	account := a.ownClaudeAccount()
	loaded := a.modelMetadataLoaded
	responses := maps.Clone(a.responsesModels)
	toolCalling := maps.Clone(a.toolCallingModes)
	efforts := maps.Clone(a.reasoningEfforts)
	windows := maps.Clone(a.contextWindows)
	providerUsage := maps.Clone(a.providerUsageModels)
	a.modelMetadataMu.RUnlock()
	if !loaded {
		return
	}
	// The child may run a different model than the parent, so its window is
	// resolved from the shared catalog rather than copied from the parent's.
	seeded := windows[child.Model()]
	child.modelMetadataMu.Lock()
	if runsOnClaudeCode(childModel) && account != child.ownClaudeAccount() {
		child.modelMetadataMu.Unlock()
		return
	}
	child.responsesModels = responses
	child.toolCallingModes = toolCalling
	child.reasoningEfforts = efforts
	child.contextWindows = windows
	child.apiContextWindow = seeded
	child.contextRefreshModel = child.Model()
	if seeded == 0 && strings.HasPrefix(child.contextRefreshModel, "org:") {
		child.contextRefreshAfter = time.Now().Add(unknownContextRefreshInterval)
	}
	child.providerUsageModels = providerUsage
	child.modelMetadataLoaded = true
	child.usage.SetPricing(a.usage.PricingSnapshot())
	child.usage.SetContextLimit(ContextWindowFor(seeded), seeded == 0)
	child.modelMetadataMu.Unlock()
}

// Subagent returns the live child agent for id, or nil.
func (a *Agent) Subagent(id string) *Agent {
	return a.subagentById(id)
}

func (a *Agent) DirectSubagent(id, text string) (noteID string, delivered bool) {
	root := a.subagentRoot()
	child := root.subagentById(id)
	if child == nil {
		return "", false
	}
	return root.directSubagent(child, id, userNote{text: text})
}

func (a *Agent) directSubagent(child *Agent, id string, note userNote) (noteID string, delivered bool) {
	noteID, delivered = child.steer(note)
	if !delivered {
		return "", false
	}
	a.emitSubagent(AgentStreamEvent{Type: "subagent_action", ID: id, Content: "received direction"})
	return noteID, true
}

// subagentById returns the live child agent for id, or nil.
func (a *Agent) subagentById(id string) *Agent {
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	defer root.subagentsMu.Unlock()
	return root.subagents[id]
}

// Subagents lists the session root's live children in spawn order, but not those the user dismissed.
func (a *Agent) Subagents() []serverapi.Subagent {
	return a.subagentList(false)
}

// subagentList is Subagents, with the dismissed children too when withDismissed is set.
func (a *Agent) subagentList(withDismissed bool) []serverapi.Subagent {
	root := a.subagentRoot()
	usage := root.SubagentUsage()
	root.subagentsMu.Lock()
	defer root.subagentsMu.Unlock()
	ids := slices.SortedFunc(maps.Keys(root.subagents), compareTaskIds)
	out := make([]serverapi.Subagent, 0, len(ids))
	for _, id := range ids {
		if !withDismissed && root.subagentDismissed[id] {
			continue
		}
		child := root.subagents[id]
		info := serverapi.Subagent{ID: id, Description: id, Color: child.agentColor, Model: child.Model(), Status: serverapi.SubagentDone}
		if s := child.session; s != nil {
			if s.Description != "" {
				info.Description = s.Description
			}
			info.AgentType = s.AgentType
		}
		if run := root.subagentRuns[id]; run != nil {
			run.describe(&info)
		}
		if child.betweenTaskTurns.Load() {
			info.Status, info.EndedAt = serverapi.SubagentRunning, nil
		}
		if u, ok := usage[id]; ok {
			info.Usage = &u
		}
		out = append(out, info)
	}
	return out
}

// subagentRun is where a child's latest run stands, a delegated task or a turn the user prompted; one revived from disk has none.
type subagentRun struct {
	// active counts the runs in flight: a follow-up task can wait behind a turn the user prompted.
	active         int
	started, ended time.Time
	status         serverapi.SubagentStatus
}

func (r *subagentRun) describe(info *serverapi.Subagent) {
	started := r.started
	info.StartedAt = &started
	if r.active > 0 {
		info.Status = serverapi.SubagentRunning
		return
	}
	ended := r.ended
	info.Status, info.EndedAt = r.status, &ended
}

// endedAs names how a run ended; a stop is the user's own act, not a failure.
func endedAs(failed, interrupted bool) serverapi.SubagentStatus {
	switch {
	case interrupted:
		return serverapi.SubagentStopped
	case failed:
		return serverapi.SubagentFailed
	}
	return serverapi.SubagentDone
}

func (a *Agent) subagentRunLocked(id string) *subagentRun {
	if a.subagentRuns == nil {
		a.subagentRuns = map[string]*subagentRun{}
	}
	if a.subagentRuns[id] == nil {
		a.subagentRuns[id] = &subagentRun{}
	}
	return a.subagentRuns[id]
}

// beginSubagentRun marks a registered child running, and listed again if it was dismissed. It is called before the
// run's start is announced, so a list read on that event already says so.
func (a *Agent) beginSubagentRun(id string) {
	a.dismissMu.Lock()
	defer a.dismissMu.Unlock()
	a.subagentsMu.Lock()
	child := a.subagents[id]
	if child == nil {
		a.subagentsMu.Unlock()
		return
	}
	run := a.subagentRunLocked(id)
	run.active++
	if !child.betweenTaskTurns.Load() {
		run.started = time.Now()
	}
	run.ended = time.Time{}
	dismissed := a.subagentDismissed[id]
	delete(a.subagentDismissed, id)
	a.subagentsMu.Unlock()
	if dismissed {
		child.recordDismissed(false)
	}
}

var (
	errNoSuchSubagent  = errors.New("no such subagent")
	errSubagentRunning = errors.New("the subagent is still running")
)

// DismissSubagent takes an idle child off the session's list. It stays registered, so a task_id follow-up or a
// message still reaches it, and running again lists it again.
func (a *Agent) DismissSubagent(id string) error {
	a = a.subagentRoot()
	a.dismissMu.Lock()
	defer a.dismissMu.Unlock()
	a.subagentsMu.Lock()
	child := a.subagents[id]
	if child == nil {
		a.subagentsMu.Unlock()
		return errNoSuchSubagent
	}
	if run := a.subagentRuns[id]; child.betweenTaskTurns.Load() || run != nil && run.active > 0 {
		a.subagentsMu.Unlock()
		return errSubagentRunning
	}
	if a.subagentDismissed == nil {
		a.subagentDismissed = map[string]bool{}
	}
	a.subagentDismissed[id] = true
	a.subagentsMu.Unlock()
	child.recordDismissed(true)
	return nil
}

// recordDismissed keeps the child's dismissal in its header, which a resume revives it from. A header never written
// yet carries it to its first write.
func (a *Agent) recordDismissed(dismissed bool) {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	if !a.headerSaved {
		a.sessionHeaderLocked().Dismissed = dismissed
		return
	}
	if a.session.Dismissed == dismissed {
		return
	}
	a.session.Dismissed = dismissed
	_ = a.saveHeaderPreservingUpdatedAtLocked()
}

// endSubagentRun records how a run ended, before its end is announced; a child cleared since has no run left to end.
func (a *Agent) endSubagentRun(id string, status serverapi.SubagentStatus) {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	run := a.subagentRuns[id]
	if run == nil || run.active == 0 {
		return
	}
	run.active--
	run.status = status
	if run.active == 0 {
		run.ended = time.Now()
	}
}

// beginPromptedTurn marks the child running a turn the user prompted, and keeps its cancel for the stop controls until endPromptedTurn.
func (a *Agent) beginPromptedTurn(id string, cancel context.CancelFunc) {
	a.beginSubagentRun(id)
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	if a.promptedCancels == nil {
		a.promptedCancels = map[string]context.CancelFunc{}
	}
	a.promptedCancels[id] = cancel
}

func (a *Agent) endPromptedTurn(id string) {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	delete(a.promptedCancels, id)
}

// stopCancelsLocked lists what stops every child: each one's delegated task and the turn the user prompted on it.
func (a *Agent) stopCancelsLocked() []context.CancelFunc {
	return slices.AppendSeq(slices.Collect(maps.Values(a.subagentCancels)), maps.Values(a.promptedCancels))
}

func (a *Agent) SubagentUsage() map[string]serverapi.SubagentUsage {
	root := a.subagentRoot()
	root.subagentsMu.Lock()
	defer root.subagentsMu.Unlock()
	var out map[string]serverapi.SubagentUsage
	for id, child := range root.subagents {
		// Its own: a grandchild registers at the root and counts on its own row.
		in, output := child.usage.ownSnapshot()
		usage := serverapi.SubagentUsage{InputTokens: in, OutputTokens: output, LatestInputTokens: child.usage.latestPromptTokens()}
		if usage == (serverapi.SubagentUsage{}) {
			continue
		}
		if out == nil {
			out = map[string]serverapi.SubagentUsage{}
		}
		out[id] = usage
	}
	return out
}

// A stop can race the turn winding down, before it files its wait, or find a filed wait with no goroutine to cancel.
func (a *Agent) stopBackgroundRunLocked(id string, byModel bool) {
	if !a.backgroundRuns[id] {
		return
	}
	if a.stoppedRuns == nil {
		a.stoppedRuns = map[string]bool{}
	}
	a.stoppedRuns[id] = byModel || a.stoppedRuns[id]
	if wait, ok := a.taskWaits[id]; ok {
		a.stopTaskWaitLocked(wait.handedOffTaskWait)
	}
}

func (a *Agent) stopTaskWaitLocked(wait handedOffTaskWait) {
	delete(a.taskWaits, wait.Task)
	a.recordSubagentOutcomeLocked(subagentOutcome{id: wait.Task, description: wait.Description, remote: wait.Remote, err: context.Canceled})
}

// StopSubagent cancels the child's in-flight work: its delegated task and the
// turn the user prompted on it.
func (a *Agent) StopSubagent(id string) {
	a = a.subagentRoot()
	a.subagentsMu.Lock()
	a.stopSubagentLocked(id, false)
}

func (a *Agent) stopSubagentLocked(id string, byModel bool) {
	a.stopBackgroundRunLocked(id, byModel)
	cancels := []context.CancelFunc{a.subagentCancels[id], a.promptedCancels[id]}
	a.subagentsMu.Unlock()
	for _, cancel := range cancels {
		if cancel != nil {
			cancel()
		}
	}
}

// stopTaskFunc is the root's: only it launches background tasks.
func (a *Agent) stopTaskFunc() func(string) string {
	if a.depth > 0 {
		return nil
	}
	return a.stopTaskForModel
}

func (a *Agent) stopTaskForModel(id string) string {
	a.subagentsMu.Lock()
	if !a.backgroundRuns[id] {
		var running []string
		for _, rid := range slices.SortedFunc(maps.Keys(a.backgroundRuns), compareTaskIds) {
			running = append(running, a.taskLabelLocked(rid))
		}
		a.subagentsMu.Unlock()
		if len(running) == 0 {
			return fmt.Sprintf("Error: no running subagent with id %s. No subagents are running.", id)
		}
		return fmt.Sprintf("Error: no running subagent with id %s. Running subagents: %s", id, strings.Join(running, ", "))
	}
	label, started := a.taskLabelLocked(id), a.subagents[id] != nil
	a.stopSubagentLocked(id, true)
	if !started {
		return fmt.Sprintf("Stopped %s before it started, so it delivers no result; start the work again with Task if it is still needed.", label)
	}
	return fmt.Sprintf("Stopped %s; it delivers no result. Pass %s as task_id to resume it.", label, id)
}

func (a *Agent) taskLabelLocked(id string) string {
	if desc := a.taskDescriptionLocked(id); desc != "" {
		return id + " (" + desc + ")"
	}
	return id
}

// taskDescriptionLocked is the task's description, empty while it waits for a slot.
func (a *Agent) taskDescriptionLocked(id string) string {
	if child := a.subagents[id]; child != nil && child.session != nil {
		return child.session.Description
	}
	return ""
}

// StopAllSubagents cancels every registered child's in-flight turn.
func (a *Agent) StopAllSubagents() {
	a = a.subagentRoot()
	a.subagentsMu.Lock()
	for id := range a.backgroundRuns {
		a.stopBackgroundRunLocked(id, false)
	}
	cancels := a.stopCancelsLocked()
	a.subagentsMu.Unlock()
	for _, c := range cancels {
		c()
	}
}

// ClearSubagents stops every child and forgets it, releasing retained
// conversation histories, resetting the session's spawn budget, and reaping
// isolated worktrees that hold no work; used by /clear so the fresh
// conversation starts with a clean slate.
func (a *Agent) ClearSubagents(ctx context.Context) {
	a = a.subagentRoot()
	a.shellTasks.KillAll()
	a.subagentsMu.Lock()
	cancels := a.stopCancelsLocked()
	children := slices.Collect(maps.Values(a.subagents))
	worktrees := a.subagentWorktrees
	dropped := a.pendingResults
	a.subagents = nil
	a.subagentCancels = nil
	a.promptedCancels = nil
	a.subagentRuns = nil
	a.subagentDismissed = nil
	a.subagentStarts = nil
	a.pendingResults = nil
	a.backgroundRuns = nil
	a.stoppedRuns = nil
	a.taskWaits = nil
	a.subagentWorktrees = nil
	a.subagentEpoch++
	a.subagentsMu.Unlock()
	// A saved command's result left unmarked would load the conversation the user just cleared to report it.
	for _, r := range dropped {
		if r.delivered != nil {
			r.delivered()
		}
	}
	// Detach before cancelling: a child whose final request is already in flight
	// still reports its usage, and the session it belonged to is gone — those
	// tokens must not land on the freshly reset totals.
	for _, child := range children {
		if child.usage != nil {
			child.usage.SetRollup(nil)
		}
	}
	for _, c := range cancels {
		c()
	}
	// Reap only after the canceled children actually stop: cancellation lands
	// at the child's next context check, and deleting a worktree under a
	// still-writing child would race its in-flight tool. Off-thread so /clear
	// stays responsive.
	workspace := a.workspace
	cleanupCtx := context.WithoutCancel(ctx)
	go func() {
		for _, child := range children {
			child.WaitForTurnTimeout(subagentReapWait)
			_ = child.closeOwnMCP()
			child.closeAntigravity()
		}
		for _, wt := range worktrees {
			removeSubagentWorktreeIfClean(cleanupCtx, workspace, wt, a.unacceptedRepositoryChange)
		}
	}()
}

// reapCleanSubagentWorktrees removes isolated worktrees holding no work while
// leaving the children registered; used at session close, where dirty worktrees
// must survive as the only copy of an isolated child's changes.
func (a *Agent) reapCleanSubagentWorktrees(ctx context.Context) {
	a.subagentsMu.Lock()
	worktrees := a.subagentWorktrees
	children := slices.Collect(maps.Values(a.subagents))
	a.subagentWorktrees = nil
	a.subagentsMu.Unlock()
	if len(worktrees) == 0 {
		return
	}
	// Removing a worktree under a still-writing child would race its in-flight
	// tool, so stop the children and let their turns unwind first — the same
	// ordering /clear uses, but inline: the process is exiting behind this call.
	a.StopAllSubagents()
	// A turn started from the switcher registers its cancel only on the TUI
	// session (gone by now), so StopAllSubagents can't reach it; bound the wait
	// so exit can't hang on such a child. removeSubagentWorktreeIfClean still
	// refuses any worktree with uncommitted work, so a child that outlasts the
	// deadline keeps its tree rather than losing it.
	for _, child := range children {
		child.WaitForTurnTimeout(subagentReapWait)
	}
	for _, wt := range worktrees {
		removeSubagentWorktreeIfClean(ctx, a.workspace, wt, a.unacceptedRepositoryChange)
	}
}

// subagentReapWait bounds how long session close waits for a child's turn to
// unwind before reaping worktrees, so a wedged child can't hang process exit.
const subagentReapWait = 5 * time.Second

// emitSubagent uses the streaming turn's channel, or the daemon out-of-band once the turn ended or its teardown won the send.
// startedByBackgroundAgent reports whether a background agent, rather than a turn, started subagent id, directly or further up its line.
func (a *Agent) startedByBackgroundAgent(id string) bool {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	child := a.subagents[id]
	if child == nil {
		return false
	}
	for spawner := child.spawnedBy; spawner != nil && spawner != a; spawner = spawner.spawnedBy {
		if a.backgroundRuns[spawner.taskId] {
			return true
		}
	}
	return false
}

func (a *Agent) emitSubagent(ev AgentStreamEvent) {
	ev.OutsideTurns = a.startedByBackgroundAgent(ev.ID)
	switch {
	case ev.ReplyID != "":
	case ev.Type == "subagent_delivered":
		ev.ReplyID, ev.Before = a.currentReply(), a.leadingPrompt()
	case ev.Type == "subagent_start" && !ev.OutsideTurns:
		ev.ReplyID = a.frameReply()
	}
	// The lock is held across the call so the turn goroutine can clear the
	// hook under it before closing its channel (no send-on-closed). Holding
	// it cannot wedge: teardown cancels the send context before waiting on
	// this mutex, aborting any in-flight blocked send.
	a.subagentEmitMu.Lock()
	if emit := a.subagentEmit; emit != nil {
		delivered := emit(ev)
		a.subagentEmitMu.Unlock()
		if delivered {
			return
		}
	} else {
		a.subagentEmitMu.Unlock()
	}
	if a.uiSend != nil {
		a.uiSend(subagentEventMsg{
			Type:        ev.Type,
			ID:          ev.ID,
			CallID:      ev.CallID,
			Description: ev.Name,
			Action:      ev.Content,
			Args:        ev.Args,
			Summary:     ev.Result,
			IsError:     ev.IsError,
			Background:  ev.Background,
			Color:       ev.Color,
			Notice:      ev.Notice,
			AgentType:   ev.AgentType,
			NoteID:      ev.NoteID,
			Decision:    ev.Decision,
			Interrupted: ev.Interrupted,
			ReplyID:     ev.ReplyID,
			Before:      ev.Before,
		})
	}
}

type subagentEventMsg struct {
	Type        string
	ID          string
	CallID      string
	Description string
	Action      string
	Args        string // a step's tool arguments, or a start's prompt
	Summary     string
	IsError     bool
	Background  bool
	Color       string
	Notice      string
	AgentType   string
	NoteID      string
	Decision    *serverapi.ToolDecision
	Interrupted bool
	ReplyID     string
	Before      string
}

// hasSubagentEventSurface reports whether a streaming turn or the daemon would take an event this agent emits.
func (a *Agent) hasSubagentEventSurface() bool {
	a.subagentEmitMu.Lock()
	defer a.subagentEmitMu.Unlock()
	return a.subagentEmit != nil || a.uiSend != nil
}

func (a *Agent) setSubagentEmit(emit func(AgentStreamEvent) bool) {
	a.subagentEmitMu.Lock()
	a.subagentEmit = emit
	a.subagentEmitMu.Unlock()
}
