package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const (
	goalConditionLimit = 4000
	// goalEvaluatorBudgetTokens caps the transcript excerpt the evaluator reads.
	// The verdict only needs the evidence recent turns surfaced, and this request
	// runs once per turn.
	goalEvaluatorBudgetTokens = int64(8_000)
)

type goalState string

const (
	goalActive   goalState = "active"
	goalPaused   goalState = "paused"
	goalAchieved goalState = "achieved"
	goalCleared  goalState = "cleared"
)

// sessionGoal is the session's standing completion condition. Only the condition
// and state persist; the counters are per-run and restart on resume.
type sessionGoal struct {
	condition  string
	state      goalState
	startedAt  time.Time
	stoppedAt  time.Time     // when the loop last stopped running; zero while it runs
	pausedFor  time.Duration // time spent paused, which does not count as working
	turns      int
	checking   bool // an evaluation is in flight; clients render it as activity
	held       bool // active in the session file, but paused here until releaseGoal
	remote     bool // the origin its loop's turns run at
	lastReason string
	baseIn     int64
	baseOut    int64
}

// goalVerdict is one evaluation of the goal condition. ContinuePrompt is the
// next turn's directive, empty once the goal is met or no longer running.
type goalVerdict struct {
	Met            bool
	Condition      string
	Reason         string
	Turns          int
	ContinuePrompt string
}

// elapsed is how long the goal has been working, which a pause suspends and
// achieving stops for good.
func (g *sessionGoal) elapsed() time.Duration {
	if !g.stoppedAt.IsZero() {
		return g.stoppedAt.Sub(g.startedAt) - g.pausedFor
	}
	return time.Since(g.startedAt) - g.pausedFor
}

func goalWord(arg string, words ...string) bool {
	return slices.Contains(words, strings.ToLower(arg))
}

const goalUsage = "Usage:\n" +
	"  /goal <condition>   work until the condition is met, checking after every turn\n" +
	"  /goal               show the current or most recently achieved goal\n" +
	"  /goal edit <text>   rewrite the current goal's condition, keeping its progress\n" +
	"  /goal clear         stop working toward the goal\n" +
	"  /goal pause         stop the loop but keep the condition\n" +
	"  /goal resume        pick a paused loop back up\n\n" +
	"The loop runs until the condition is met, so bound it in the condition itself,\n" +
	"e.g. \"npm test exits 0, or stop after 20 turns\"."

// GoalCommand only reads and stops: the turn a set or resumed goal owes is the
// session's to start, and an agent driven without one (a subagent, an in-process
// run) has no session to start it.
func (a *Agent) GoalCommand(args string) (string, error) {
	output, _, err := a.setGoal(args)
	return output, err
}

// setGoal is GoalCommand plus the prompt to run immediately, empty for the forms
// that only read or stop.
func (a *Agent) setGoal(args string) (output, prompt string, err error) {
	return a.setGoalFrom(args, false)
}

// setGoalFrom is setGoal for a caller whose origin the goal's loop then runs at.
func (a *Agent) setGoalFrom(args string, remote bool) (output, prompt string, err error) {
	arg := strings.TrimSpace(args)
	switch {
	case arg == "":
		return a.goalStatusText(), "", nil
	case goalWord(arg, "clear", "stop", "off", "reset", "none", "cancel"):
		return a.clearGoalCommand(), "", nil
	case goalWord(arg, "resume", "continue"):
		return a.resumeGoalCommand(remote)
	case goalWord(arg, "pause", "hold"):
		return a.pauseGoalCommand(), "", nil
	}
	verb, rest := arg, ""
	if i := strings.IndexFunc(arg, unicode.IsSpace); i >= 0 {
		verb, rest = arg[:i], strings.TrimSpace(arg[i:])
	}
	if goalWord(verb, "edit") {
		return a.editGoalCommand(arg, rest, remote)
	}
	if err := checkGoalLength(arg); err != nil {
		return "", "", err
	}

	in, out := a.UsageTokens()
	a.goalMu.Lock()
	a.startGoalLocked(arg, remote, in, out)
	a.goalMu.Unlock()
	a.persistGoal()
	return "Goal set: " + arg, goalTurnPrompt(arg, ""), nil
}

// goalRemote is whoever set, resumed, or edited the goal, never whoever last drove the session.
func (a *Agent) goalRemote() bool {
	a.goalMu.Lock()
	defer a.goalMu.Unlock()
	return a.goal != nil && a.goal.remote
}

func checkGoalLength(condition string) error {
	if n := utf8.RuneCountInString(condition); n > goalConditionLimit {
		return problems.GoalTooLong.Newf("goal condition is %d characters; the limit is %d", n, goalConditionLimit)
	}
	return nil
}

// goalReadOnly reports whether /goal args only read the goal.
func goalReadOnly(args string) bool {
	arg := strings.TrimSpace(args)
	return arg == "" || goalWord(arg, "edit")
}

func (a *Agent) startGoalLocked(condition string, remote bool, in, out int64) {
	a.goal = &sessionGoal{condition: condition, state: goalActive, remote: remote, startedAt: time.Now(), baseIn: in, baseOut: out}
}

func (g *sessionGoal) unfinished() bool {
	return g != nil && (g.state == goalActive || g.state == goalPaused)
}

func (a *Agent) goalUnfinished() bool {
	a.goalMu.Lock()
	defer a.goalMu.Unlock()
	return a.goal.unfinished()
}

// sessionRoot reports an agent whose turns are its session's own, not a subagent's or a hook verifier's.
func (a *Agent) sessionRoot() bool {
	return a.depth == 0 && a.SessionId() != ""
}

// goalTools is nil off a session's root: no loop continues a subagent's or a hook verifier's turns.
func (a *Agent) goalTools() goalHost {
	if !a.sessionRoot() {
		return nil
	}
	return a
}

// CreateGoal never replaces an unfinished goal and starts no turn: the calling turn's end arms the first check.
func (a *Agent) CreateGoal(condition string) error {
	condition = strings.TrimSpace(condition)
	if condition == "" {
		return errors.New("goal condition must not be empty")
	}
	if err := checkGoalLength(condition); err != nil {
		return err
	}
	in, out := a.UsageTokens()
	a.goalMu.Lock()
	if a.goal.unfinished() {
		existing := a.goal.condition
		a.goalMu.Unlock()
		return fmt.Errorf("cannot create a new goal because this session has an unfinished goal: %q. Only the user can replace or clear it, with /goal", existing)
	}
	// The calling turn's origin, which the engine holds for exactly that turn.
	a.startGoalLocked(condition, a.engine.RemoteTurn(), in, out)
	a.goalMu.Unlock()
	a.persistGoal()
	return nil
}

// PauseGoalForModel pauses at the user's request relayed through the model.
func (a *Agent) PauseGoalForModel() (string, error) {
	if a.PauseGoal() {
		return "Goal paused. Tell the user it is paused and that /goal resume picks it back up. Stop working toward it.", nil
	}
	if a.goalUnfinished() {
		return "The goal is already paused.", nil
	}
	return "", errors.New("cannot update goal because this session has no unfinished goal")
}

// goalStatusForModel is get_goal's answer: what /goal shows, without the slash-command usage.
func (a *Agent) goalStatusForModel() string {
	a.goalMu.Lock()
	none := a.goal == nil || a.goal.state == goalCleared
	a.goalMu.Unlock()
	if none {
		return "No goal is set."
	}
	return a.goalStatusText()
}

// GoalCondition is the unfinished goal's condition, empty with none standing.
func (a *Agent) GoalCondition() (string, error) {
	a.goalMu.Lock()
	defer a.goalMu.Unlock()
	if !a.goal.unfinished() {
		return "", nil
	}
	return a.goal.condition, nil
}

// editGoalCommand keeps the run's counters; an active goal gets a fresh directive, since the edit strands any armed check.
func (a *Agent) editGoalCommand(arg, condition string, remote bool) (output, prompt string, err error) {
	if condition == "" {
		current, _ := a.GoalCondition()
		if current == "" {
			return "No goal set", "", nil
		}
		return "Current goal: " + current + "\n\nUsage: /goal edit <condition>", "", nil
	}
	editErr, setErr := checkGoalLength(condition), checkGoalLength(arg)
	in, out := a.UsageTokens()
	a.goalMu.Lock()
	goal := a.goal
	// Decided under the lock that edits, so a goal finishing meanwhile cannot drop the text.
	if !goal.unfinished() {
		// With no goal to edit, "edit" is the condition's first word.
		if setErr != nil {
			a.goalMu.Unlock()
			return "", "", setErr
		}
		a.startGoalLocked(arg, remote, in, out)
		a.goalMu.Unlock()
		a.persistGoal()
		return "Goal set: " + arg, goalTurnPrompt(arg, ""), nil
	}
	if editErr != nil {
		a.goalMu.Unlock()
		return "", "", editErr
	}
	goal.condition = condition
	goal.lastReason = ""
	// Paused too: whoever wrote the condition is the authority any later resume runs it at.
	goal.remote = remote
	active := goal.state == goalActive && !goal.held
	a.goalMu.Unlock()
	a.persistGoal()
	if !active {
		return "Goal updated (paused): " + condition, "", nil
	}
	return "Goal updated: " + condition, goalTurnPrompt(condition, ""), nil
}

// goalResponse answers a /goal call with the unfinished goal as the call left it.
func (a *Agent) goalResponse(output string) serverapi.GoalResponse {
	resp := serverapi.GoalResponse{Output: output, Status: a.GoalStatus()}
	a.goalMu.Lock()
	if a.goal.unfinished() {
		resp.Condition, resp.Reason = a.goal.condition, a.goal.lastReason
	}
	a.goalMu.Unlock()
	if resp.Condition != "" {
		_, turns, in, out := a.goalRun()
		resp.Turns, resp.Tokens = turns, in+out
	}
	return resp
}

func (a *Agent) GoalStatus() serverapi.GoalStatus {
	a.goalMu.Lock()
	defer a.goalMu.Unlock()
	if a.goal == nil {
		return serverapi.GoalStatus{}
	}
	return serverapi.GoalStatus{
		Active:    a.goal.state == goalActive && !a.goal.held,
		Paused:    a.goal.state == goalPaused || a.goal.held,
		Checking:  a.goal.checking,
		ElapsedMs: a.goal.elapsed().Milliseconds(),
	}
}

// PauseGoal stops the loop without forgetting the condition, so an interrupt
// does not throw away what the user asked for. It reports whether one was active.
func (a *Agent) PauseGoal() bool {
	a.goalMu.Lock()
	paused := a.goal != nil && a.goal.state == goalActive
	if paused {
		a.goal.state = goalPaused
		a.goal.held = false
		if a.goal.stoppedAt.IsZero() {
			a.goal.stoppedAt = time.Now()
		}
	}
	a.goalMu.Unlock()
	if paused {
		a.persistGoal()
	}
	return paused
}

// ResumeGoal restarts a paused loop and reports whether one was paused. Only
// /goal resume calls it, so a person can message a session whose goal they
// paused without setting the loop going again.
func (a *Agent) ResumeGoal() bool {
	a.goalMu.Lock()
	resumed := a.goal != nil && a.goal.state == goalPaused
	if resumed {
		a.goal.state = goalActive
		a.goal.restartClock()
	}
	a.goalMu.Unlock()
	if resumed {
		a.persistGoal()
	}
	return resumed
}

// restartClock takes the time the goal stood still off its elapsed time; startedAt stays the moment it was set.
func (g *sessionGoal) restartClock() {
	if !g.stoppedAt.IsZero() {
		g.pausedFor += time.Since(g.stoppedAt)
		g.stoppedAt = time.Time{}
	}
}

// holdGoal keeps an active goal from running until releaseGoal, and reports whether there is one. The session file
// still has it active, so the next load goes on with it.
func (a *Agent) holdGoal() bool {
	a.goalMu.Lock()
	defer a.goalMu.Unlock()
	if a.goal == nil || a.goal.state != goalActive {
		return false
	}
	a.goal.held, a.goal.stoppedAt = true, time.Now()
	return true
}

func (a *Agent) goalRunsOrIsHeld() bool {
	a.goalMu.Lock()
	defer a.goalMu.Unlock()
	return a.goal != nil && a.goal.state == goalActive
}

func (a *Agent) releaseGoal() {
	a.goalMu.Lock()
	defer a.goalMu.Unlock()
	if a.goal != nil && a.goal.held {
		a.goal.held = false
		a.goal.restartClock()
	}
}

// dropGoal forgets any goal without reporting on it.
func (a *Agent) dropGoal() {
	a.goalMu.Lock()
	a.goal = nil
	a.goalMu.Unlock()
}

// restoreGoal adopts a persisted goal on resume. Only an unfinished one carries
// over, and its counters restart: the timer, turn count, and token baseline all
// measure the run in progress, not the one that saved the file.
func (a *Agent) restoreGoal(saved *SessionGoal) {
	if saved == nil || (saved.State != string(goalActive) && saved.State != string(goalPaused)) {
		a.dropGoal()
		return
	}
	in, out := a.UsageTokens()
	a.goalMu.Lock()
	now := time.Now()
	a.goal = &sessionGoal{
		condition: saved.Condition,
		state:     goalState(saved.State),
		remote:    saved.Remote == nil || *saved.Remote,
		startedAt: now,
		baseIn:    in,
		baseOut:   out,
	}
	if a.goal.state == goalPaused {
		// Restored paused, the clock has to start stopped, or the wait for someone
		// to resume counts as time spent working.
		a.goal.stoppedAt = now
	}
	a.goalMu.Unlock()
}

// EvaluateGoal judges the condition against what the conversation has surfaced
// and reports whether to keep working. A failed evaluation returns the error
// with the goal still active: the loop stops, and the next turn's end retries.
func (a *Agent) EvaluateGoal(ctx context.Context, onProgress func()) (goalVerdict, error) {
	a.goalMu.Lock()
	goal := a.goal
	if goal == nil || goal.state != goalActive {
		a.goalMu.Unlock()
		return goalVerdict{}, nil
	}
	// turns counts checks already made, and this check follows a turn of its own,
	// so the turn being judged is turns+1: reporting turns would put a "stop
	// after N turns" clause one turn late.
	condition, turns, elapsed := goal.condition, goal.turns+1, goal.elapsed()
	a.goalMu.Unlock()

	defer a.workClock().beginTurn(a.taskId)(ctx)
	reply, err := promptCompleter{agent: a}.complete(ctx, "", a.goalEvaluatorPrompt(condition, turns, elapsed), onProgress)
	if err != nil {
		return goalVerdict{}, err
	}
	met, reason, err := hooks.ParseVerdict(reply)
	if err != nil {
		return goalVerdict{}, fmt.Errorf("goal check: %w", err)
	}

	a.goalMu.Lock()
	// The same goal and condition, not just any active one: a goal replaced or
	// edited while the check ran would otherwise be scored, and possibly
	// finished, on a verdict about the condition it replaced.
	if a.goal != goal || goal.state != goalActive || goal.condition != condition {
		a.goalMu.Unlock()
		return goalVerdict{}, nil
	}
	goal.turns++
	goal.lastReason = reason
	if met {
		goal.state = goalAchieved
		goal.stoppedAt = time.Now()
	}
	verdict := goalVerdict{Met: met, Condition: condition, Reason: reason, Turns: goal.turns}
	if !met {
		verdict.ContinuePrompt = goalTurnPrompt(condition, reason)
	}
	a.goalMu.Unlock()
	// Only the state is persisted, and only achieving moves it: writing on every
	// verdict would append a header line per turn of the loop for no new fact.
	if met {
		a.persistGoal()
	}
	return verdict, nil
}

func (a *Agent) setGoalChecking(checking bool) {
	a.goalMu.Lock()
	if a.goal != nil {
		a.goal.checking = checking
	}
	a.goalMu.Unlock()
}

// goalEvaluatorPrompt asks for a verdict on the condition from the conversation
// alone. It cannot call tools, so the condition has to be provable from what the
// agent already put in the transcript.
func (a *Agent) goalEvaluatorPrompt(condition string, turns int, elapsed time.Duration) string {
	var b strings.Builder
	b.WriteString("You are the completion checker for an AI coding agent. Decide whether its goal is met right now.\n\n")
	b.WriteString("Goal condition:\n")
	b.WriteString(condition)
	fmt.Fprintf(&b, "\n\nTurns completed toward this goal so far: %d\n", turns)
	// A condition may bound itself by time as well as by turns, and the checker
	// has no clock of its own.
	fmt.Fprintf(&b, "Time spent working toward this goal so far: %s\n\n", elapsed.Truncate(time.Second))
	b.WriteString("Rules:\n")
	b.WriteString("- Answer ok=true only if the conversation below shows every part of the condition already satisfied. Work that is on track, planned, or partly done is ok=false.\n")
	b.WriteString("- You cannot run commands or read files. Judge only the evidence the agent surfaced; missing evidence is ok=false.\n")
	b.WriteString("- If the condition sets a turn or time limit, answer ok=true once that limit is reached, even with the work unfinished.\n")
	b.WriteString("- Keep the reason to one sentence. When ok=false it is the only guidance the agent gets for its next turn, so name what is still missing.\n\n")
	b.WriteString("--- Conversation ---\n\n")

	budget := min(goalEvaluatorBudgetTokens, compactInputBudget(a.platformContextWindow()))
	entries, dropped := selectSummaryMessages(a.snapshotMessages(), budget-estimateTextTokens(b.String()))
	if dropped > 0 {
		fmt.Fprintf(&b, "[... %d earlier messages omitted ...]\n\n", dropped)
	}
	for _, entry := range entries {
		b.WriteString(entry)
		b.WriteString("\n\n")
	}
	return b.String() + hooks.VerdictInstruction
}

// goalTurnPrompt restates the condition so the goal survives compaction, and
// rides in a system reminder so it never reads as something the user typed: the
// /goal invocation above it is what the user said. An empty reason is the first
// turn, which has no check behind it.
func goalTurnPrompt(condition, reason string) string {
	var b strings.Builder
	if strings.TrimSpace(reason) == "" {
		b.WriteString("Work toward this goal:\n")
		b.WriteString(condition)
		b.WriteString("\n\nSurface the evidence that proves the condition in this turn. " + goalWaitNote)
		return systemReminder(b.String())
	}
	b.WriteString("Keep working toward this goal:\n")
	b.WriteString(condition)
	b.WriteString("\n\nThe check after your last turn found it unmet: ")
	b.WriteString(reason)
	b.WriteString("\n\nContinue from where you left off, and surface the evidence that proves the condition in this turn. " + goalWaitNote)
	return systemReminder(b.String())
}

const goalWaitNote = "The goal is checked only once the background agents and commands still running when this turn ends have finished, so stop servers and watchers you no longer need before you end it."

// goalCheckinPrompt has the model check on the background work the goal's check
// has waited on; last says no further check-in comes until the user writes.
func goalCheckinPrompt(condition string, waited time.Duration, running []backgroundTask, last bool) string {
	var b strings.Builder
	b.WriteString("This goal is still active:\n")
	b.WriteString(condition)
	fmt.Fprintf(&b, "\n\nIts check has waited %d min because background work is still running:\n", int(waited.Minutes()))
	for _, t := range running {
		// Labels are the spawner's and the model's words; keep them from closing this reminder.
		fmt.Fprintf(&b, "- %s · %s · %s\n", t.id, t.kind, sanitizeNoticeField(t.label))
	}
	b.WriteString("\nCheck on their progress: BashOutput reads a command's output, and Task with an agent's task_id sends it a question or direction. If they are progressing, say so briefly and end your turn; their results continue the work. If one is stuck or no longer needed, stop a command with KillShell or redirect an agent, then continue toward the goal.")
	if last {
		b.WriteString(" No further check-in wakes this session before the user writes again, so make the current state of the work plain.")
	}
	return systemReminder(b.String())
}

// goalProgressLine is the stderr diagnostic for a run with no TUI to draw the
// step, so it has to survive being piped.
func goalProgressLine(p *serverapi.GoalProgress) string {
	switch {
	case p == nil:
		return ""
	case p.ResumeAt != nil && p.Err != "":
		return "Goal check failed: " + p.Err +
			"\nThe goal is checked again at " + p.ResumeAt.Local().Format(usageLimitTimeLayout) + "."
	case p.ResumeAt != nil:
		return "Usage limit reached. The goal is checked again at " + p.ResumeAt.Local().Format(usageLimitTimeLayout) + "."
	case p.Err != "":
		return "Goal check failed: " + p.Err +
			"\nThe goal is still set and is checked again after the next turn."
	case p.WaitedMs > 0:
		return "Goal check-in: background work still running after " +
			formatLimitWait(time.Duration(p.WaitedMs)*time.Millisecond)
	case p.Outcome == serverapi.GoalOutcomeAchieved:
		return fmt.Sprintf("Goal achieved (%s · %d %s · %s tokens)",
			(time.Duration(p.ElapsedMs) * time.Millisecond).Truncate(time.Second),
			p.Turns, pluralTurns(p.Turns), formatTokens(p.Tokens))
	case p.Outcome != "":
		return ""
	}
	return "Goal not yet met… continuing"
}

func pluralTurns(n int) string {
	if n == 1 {
		return "turn"
	}
	return "turns"
}

func (a *Agent) clearGoalCommand() string {
	a.goalMu.Lock()
	goal := a.goal
	if !goal.unfinished() {
		a.goalMu.Unlock()
		return "No goal set"
	}
	condition := goal.condition
	goal.state = goalCleared
	a.goalMu.Unlock()
	a.persistGoal()
	return "Goal cleared: " + condition
}

// pauseGoalCommand stops the loop with the condition intact, which is what
// stopping a turn means and what a client has to say out loud: cancelling a
// turn is a transport event, not a decision about the goal.
func (a *Agent) pauseGoalCommand() string {
	a.goalMu.Lock()
	goal := a.goal
	var condition string
	var state goalState
	if goal != nil {
		condition, state = goal.condition, goal.state
	}
	a.goalMu.Unlock()
	switch state {
	case goalActive:
		a.PauseGoal()
		return "Goal paused: " + condition + "\n/goal resume to pick it back up."
	case goalPaused:
		return "Goal already paused: " + condition
	}
	return "No goal set"
}

func (a *Agent) resumeGoalCommand(remote bool) (output, prompt string, err error) {
	a.goalMu.Lock()
	goal := a.goal
	var state goalState
	var condition, reason string
	if goal.unfinished() {
		state, condition, reason = goal.state, goal.condition, goal.lastReason
		// Under the lock that read it, so a goal another window sets meanwhile keeps its own origin.
		goal.remote = remote
	}
	a.goalMu.Unlock()
	switch state {
	case goalActive:
		a.releaseGoal()
		// Hand back the directive rather than only reporting: a check that failed
		// leaves the goal active with nothing armed, and "resume" should mean keep
		// going now. The session drops the turn if one is already running.
		return "Goal running: " + condition, goalTurnPrompt(condition, reason), nil
	case goalPaused:
		a.ResumeGoal()
		return "Goal resumed: " + condition, goalTurnPrompt(condition, reason), nil
	}
	return "No goal set", "", nil
}

// goalRun accounts for the current run: working time, turns evaluated, and tokens
// spent since the goal was set. Callers round the duration; rounding here would
// report a whole run as 0s.
func (a *Agent) goalRun() (elapsed time.Duration, turns int, in, out int64) {
	spentIn, spentOut := a.UsageTokens()
	a.goalMu.Lock()
	defer a.goalMu.Unlock()
	if a.goal == nil {
		return 0, 0, 0, 0
	}
	// The tracker can be reset out from under a baseline, so clamp rather than
	// report a negative spend.
	return a.goal.elapsed(), a.goal.turns,
		max(spentIn-a.goal.baseIn, 0), max(spentOut-a.goal.baseOut, 0)
}

func (a *Agent) goalStatusText() string {
	a.goalMu.Lock()
	goal := a.goal
	var condition, reason string
	var state goalState
	goOn := "/goal resume to pick it back up."
	if goal != nil {
		condition, state, reason = goal.condition, goal.state, goal.lastReason
		if goal.held {
			state, goOn = goalPaused, "It goes on once this session's owner signs in with /auth."
		}
	}
	a.goalMu.Unlock()

	if goal == nil || state == goalCleared {
		return "No goal set\n\n" + goalUsage
	}
	elapsed, turns, spentIn, spentOut := a.goalRun()
	elapsed = elapsed.Truncate(time.Second)

	var b strings.Builder
	switch state {
	case goalAchieved:
		b.WriteString("Goal achieved\n")
	case goalPaused:
		b.WriteString("Goal paused\n")
	default:
		b.WriteString("Goal active\n")
	}
	fmt.Fprintf(&b, "  Condition:  %s\n", condition)
	fmt.Fprintf(&b, "  Running:    %s · %d %s evaluated\n", elapsed, turns, pluralTurns(turns))
	fmt.Fprintf(&b, "  Tokens:     %s in · %s out\n", formatTokens(spentIn), formatTokens(spentOut))
	if reason != "" {
		fmt.Fprintf(&b, "  Last check: %s\n", reason)
	}
	if state == goalPaused {
		b.WriteString("\n  " + goOn)
	}
	return strings.TrimRight(b.String(), "\n")
}

// goalProgressTag wraps a loop step recorded into the conversation. The record is
// the wire's own payload, so what a resumed transcript rebuilds and what a live
// watcher was sent can never drift apart.
const goalProgressTag = "goal-progress"

// recordGoalProgress files a step into the conversation, so resuming shows the
// loop that drove the turns rather than assistant blocks with nothing between
// them. Only the steps a client renders are recorded: a stopped outcome carrying
// no error is a control signal, and filing it would put a line in a resumed
// transcript that the live one never showed.
func (a *Agent) recordGoalProgress(p serverapi.GoalProgress) (replyId string) {
	if p.Outcome == serverapi.GoalOutcomeStopped && p.Err == "" {
		return ""
	}
	body, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	record := parallelworks.ChatMessage{
		Role:    "user",
		Content: "<" + goalProgressTag + ">" + string(body) + "</" + goalProgressTag + ">",
	}
	// An outage can pause the check every few minutes for hours, and a pause tells the model nothing, so it is filed
	// in the transcript but kept out of the conversation the model reads.
	if p.ResumeAt != nil && p.Err != "" {
		return a.appendDisplayMessage(record, goalPauseDisplayKind)
	}
	return a.appendMessage(record)
}

// goalPauseDisplayKind files a goal check an outage held back, shown like any step but never sent to the model.
const goalPauseDisplayKind = "goal_pause"

// goalProgressViewRecord translates a recorded step into the display record a
// resumed transcript rebuilds from. The payload rides as text so it crosses the
// wire on the existing HistoryItem.
func goalProgressViewRecord(text string) (serverapi.HistoryItem, bool) {
	body, ok := innerTag(strings.TrimSpace(text), goalProgressTag)
	if !ok {
		return serverapi.HistoryItem{}, false
	}
	if _, ok := serverapi.DecodeGoalProgress(body); !ok {
		return serverapi.HistoryItem{}, false
	}
	return serverapi.HistoryItem{Kind: "goal_progress", Text: body}, true
}

// persistGoal writes the goal onto the session header, which is append-only and
// last-write-wins on load, so resume restores whatever the last write said.
func (a *Agent) persistGoal() {
	if a.SessionId() == "" {
		return
	}
	a.goalMu.Lock()
	goal := a.goal
	var saved *SessionGoal
	if goal != nil {
		saved = &SessionGoal{Condition: goal.condition, State: string(goal.state), Remote: new(goal.remote)}
	}
	a.goalMu.Unlock()
	a.updateSessionHeader(func(header *Session) { header.Goal = saved })
}
