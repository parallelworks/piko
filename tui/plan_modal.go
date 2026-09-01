package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/internal/env"
)

// Permission modes a plan approval can land in. They cross as strings because
// the tui package does not depend on the permissions package.
const (
	planModeAccept = "accept-edits"
	planModeBypass = "bypass-permissions"
)

const planTitle = "Ready to code?"

const planIntro = "Here is the plan:"

// planQuestion sits above the options, where the scrolled-away title no longer
// answers what "Yes" is agreeing to. It is kept inside 80 columns so it costs
// one row rather than two on a narrow terminal.
const planQuestion = "The agent has a plan ready to execute. Would you like to proceed?"

// planFeedbackHint is drawn under the typed row whatever the cursor is on: a row
// that appeared and vanished with the cursor would change the pane's height on
// every ↑/↓, which is the drift the fixed-height window exists to prevent.
const planFeedbackHint = "shift+tab to approve with this feedback"

// planFeedbackPlaceholder is the last row's prompt: it is a live field, so the
// label doubles as the placeholder.
const planFeedbackPlaceholder = "Tell the agent what to change"

// planEditingHint replaces the ctrl+g row while an editor holds the plan file:
// the keys that row advertises are the ones the pane is refusing.
const planEditingHint = "  ⋯ waiting for the editor · esc to stop waiting"

// planOptions are the plan approval rows, ordered most-committed first so the
// default selection is the one a user who already read the plan wants. The
// wording is Claude Code's; the last row is the feedback field rather than a
// label.
var planOptions = []string{
	"Yes, clear context and auto-accept edits",
	"Yes, auto-accept edits",
	"Yes, manually approve edits",
	planFeedbackPlaceholder,
}

// planFeedbackRow is the index of the typed row.
var planFeedbackRow = len(planOptions) - 1

const (
	// planFixedRows is every row the frame owes besides the scrolled plan, the
	// question, and the options: the accent rule, a blank, the closing rule, a
	// blank, the ctrl+g line, the status line footerView always appends, and the
	// one transcript row relayout clamps the viewport to. Undercounting any of
	// them makes the frame taller than the terminal, which pushes the bottom of
	// the panel off screen.
	planFixedRows = 7
	// planMinWindow is the smallest plan window worth keeping the explanatory
	// rows for; below it they are shed instead.
	planMinWindow = 3
)

// planReview is the plan-approval overlay's state.
type planReview struct {
	body string
	path string
	// remote is a session hosted elsewhere: its plan path resolves here too, so
	// the row that would advertise an editor names the filesystem instead.
	remote bool
	lines  []string // body rendered to width; rebuilt when width is 0
	width  int
	scroll int
	picker picker
	// feedback is the last row, typed into directly rather than opening a
	// second prompt over the plan the user is describing changes to.
	feedback textinput.Model
	response chan<- PlanDecision
	// shownAt gates answer keys briefly after the pane appears: it swaps in
	// asynchronously, and an in-flight Enter must not approve a plan.
	shownAt time.Time
	// editing is a GUI editor open on the plan file, which the pane stays on
	// screen for rather than releasing the terminal it never wanted.
	editing bool
	done    <-chan struct{}
}

// newPlanFeedbackInput builds the last row's field. It carries no prompt of its
// own: the row's "4. " number is the prompt.
func newPlanFeedbackInput() textinput.Model {
	ti := baseTextInput()
	ti.Prompt = ""
	return ti
}

// planOptionRows is what the option block costs, measured rather than assumed:
// a label wraps at a narrow width, and an unmeasured wrap is a row the pane
// would take from the terminal instead of from the plan.
func planOptionRows(width int, withHint bool) int {
	rows := 0
	if withHint {
		rows++
	}
	for i := range planOptions {
		rows += planRowHeight(i, width)
	}
	return rows
}

// planRowHeight is one option row's height in screen lines. The click hit-test
// and the height budget both ask here: measuring the typed row as a wrapped
// label made a click below the field land on it, and a plan needing that row's
// note would be rejected by a click aimed at the hint under it.
func planRowHeight(i, width int) int {
	if i == planFeedbackRow {
		return 1 // the field is one clipped line, typed or not
	}
	return askOptionHeight(planOptions[i], "", width, askIndent(i, false))
}

// planChromeRows is what the pane costs besides the scrolling window, and
// whether there is room for the rows that explain the prompt rather than make
// it — the question above the options and the shift+tab hint under the field.
// A terminal too short for both keeps the plan and the options.
func planChromeRows(width, height int) (rows int, explain bool) {
	explain = height <= 0 || height >= planFixedRows+planOptionRows(width, true)+planQuestionRows(width)+planMinWindow
	rows = planFixedRows + planOptionRows(width, explain)
	if explain {
		rows += planQuestionRows(width)
	}
	return rows, explain
}

// budget is how many rows the scrolling half of the pane gets. It follows the
// session preview's sizing rather than pickerRowBudget, which caps at 15 rows.
func (p *planReview) budget(width, height int) int {
	if height <= 0 {
		return 15
	}
	rows, _ := planChromeRows(width, height)
	return max(height-rows, 1)
}

// planQuestionRows is the question's height plus the blank above its rule and
// the blank below it — the rule itself is counted in planFixedRows, since a
// divider is drawn there whether or not the question is. The question is two
// lines on a terminal narrow enough to wrap it.
func planQuestionRows(width int) int {
	return lipgloss.Height(wrapPanelText(planQuestion, width, 0)) + 2
}

// planQuestionRule is the accent-colored divider introducing the question. It is
// thin where the panel's top rule is heavy, so the two read as different edges.
func planQuestionRule(width int) string {
	return panelRuleStyle.Render(strings.Repeat("─", max(width, 1)))
}

// render fills lines for width, reusing the cache until a resize invalidates it.
// The title and intro lead the scrolled content rather than pinning above it:
// they are worth one read, and pinned they would cost the plan four rows for
// the whole review.
func (p *planReview) render(width int) {
	if p.width != 0 {
		return
	}
	w := max(width-2, 20)
	body := strings.TrimRight(RenderMarkdown(p.body, w), "\n")
	// Split the head with the body: a title wrapped on a narrow terminal is two
	// screen rows, and one entry standing for two breaks the window's row count.
	head := boldStyle.Render(wrapPanelText(planTitle, width, 0)) + "\n\n" + planIntro + "\n" + ruleLine(width)
	p.lines = strings.Split(head+"\n"+body, "\n")
	p.width = w
}

// clampScroll bounds the offset so the last line lands on the last row. The
// limit leaves a row for the ↑ marker, which is drawn from inside the window.
func (p *planReview) clampScroll(rows int) {
	limit := 0
	if len(p.lines) > rows {
		limit = len(p.lines) - rows + 1
	}
	p.scroll = min(max(p.scroll, 0), limit)
}

// optionsTopOffset is the footer-relative row of the first option, so a click
// lands on the row that was drawn. A plan shorter than the budget draws fewer
// rows than it is allowed, so the window is measured rather than assumed.
func (p *planReview) optionsTopOffset(width, height int) int {
	p.render(width)
	start, end, above, below := p.window(p.budget(width, height))
	_, explain := planChromeRows(width, height)
	rows := 2 + (end - start) + 1 // rule, blank, window, rule
	if explain {
		rows += planQuestionRows(width)
	}
	if above {
		rows++
	}
	if below {
		rows++
	}
	return rows
}

// window is the visible slice of the plan plus whether each end is marked. The
// markers come out of rows rather than adding to them, so the pane is the same
// height at every scroll position and the options below it hold still.
func (p *planReview) window(rows int) (start, end int, above, below bool) {
	p.clampScroll(rows)
	start = p.scroll
	avail := rows
	if start > 0 {
		above, avail = true, avail-1
	}
	if start+avail < len(p.lines) {
		below, avail = true, avail-1
	}
	return start, min(start+max(avail, 0), len(p.lines)), above, below
}

// onFeedbackRow reports whether the cursor sits on the typed row.
func (p *planReview) onFeedbackRow() bool { return p.picker.cursor == planFeedbackRow }

// inGrace reports whether the pane appeared too recently to be answered — by a
// key or by a click, both of which may have been aimed at what it covered.
func (p *planReview) inGrace() bool { return time.Since(p.shownAt) < confirmKeyGrace }

// planRowKey maps a digit to the row it selects. Both key paths ask here, so
// they cannot disagree about how many rows there are to select.
func planRowKey(key string) (int, bool) {
	if len(key) != 1 || key[0] < '1' {
		return 0, false
	}
	row := int(key[0] - '1')
	return row, row < len(planOptions)
}

// answerKey reports whether a key decides the prompt rather than moving around
// inside it. Digits answer only away from the typed row, where they are text.
func (p *planReview) answerKey(key string) bool {
	if _, ok := planRowKey(key); ok {
		return !p.onFeedbackRow()
	}
	switch key {
	case "enter", "esc", "shift+tab":
		return true
	}
	return false
}

// planEvent is what a key press on the plan approval prompt decides.
type planEvent int

const (
	planNone planEvent = iota
	planApprove
	planEdit // open the plan file in an external editor
	planCancel
)

// applyPlanKey moves the cursor for a key press on the plan prompt and reports
// what the caller should do next.
func applyPlanKey(key string, cursor *int) planEvent {
	if row, ok := planRowKey(key); ok {
		*cursor = row
		return planNone
	}
	switch key {
	case "up", "k":
		if *cursor > 0 {
			*cursor--
		}
	case "down", "j":
		if *cursor < len(planOptions)-1 {
			*cursor++
		}
	case "ctrl+g":
		return planEdit
	case "esc":
		return planCancel
	case "enter":
		return planApprove
	}
	return planNone
}

// planApprovalMode maps an approve row to the mode the session lands in.
// Clearing the context is a fresh start with no history to review against, so
// it lands in the same unprompted mode as row 2.
func planApprovalMode(cursor int) (mode string, clear bool) {
	switch cursor {
	case 0:
		return planModeBypass, true
	case 1:
		return planModeBypass, false
	default:
		return planModeAccept, false
	}
}

// view renders the review pane: the plan scrolling in place above the options,
// so a long plan is read where it is decided on rather than behind the prompt.
func (p *planReview) view(width, height int) string {
	p.render(width)
	start, end, above, below := p.window(p.budget(width, height))

	var b strings.Builder
	b.WriteString(panelRule(width) + "\n\n")
	if above {
		b.WriteString(moreAboveLine(start))
	}
	for _, line := range p.lines[start:end] {
		b.WriteString(line + "\n")
	}
	if below {
		b.WriteString(moreBelowLine(len(p.lines) - end))
	}
	// The plan ends on a blank, then the rule introduces the question it sits
	// directly above — the rule belongs to the prompt, not to the plan.
	_, explain := planChromeRows(width, height)
	if explain {
		b.WriteString("\n" + planQuestionRule(width) + "\n")
		b.WriteString(wrapPanelText(planQuestion, width, 0) + "\n\n")
	} else {
		b.WriteString(ruleLine(width) + "\n")
	}
	for i, opt := range planOptions {
		if i == planFeedbackRow {
			b.WriteString(p.feedbackRow(width))
			if explain {
				b.WriteString(dimStyle.Render(strings.Repeat(" ", askIndent(i, false))+planFeedbackHint) + "\n")
			}
			continue
		}
		b.WriteString(askOptionRow(i, p.picker.cursor, len(planOptions), opt, "", false, false, width))
	}
	if hint := p.hintLine(width); hint != "" {
		b.WriteString("\n" + dimStyle.Render(ansi.Truncate(hint, max(width, 1), "…")) + "\n")
	}
	return b.String()
}

// hintLine is the row under the options: what the pane awaits while an editor
// holds the plan, and where the plan file is otherwise. view truncates it to the
// one row planFixedRows budgets; a second would push the pane off the terminal.
func (p *planReview) hintLine(width int) string {
	if p.editing {
		return planEditingHint
	}
	if p.path == "" {
		return ""
	}
	const indent = "  "
	if p.remote {
		return indent + planRemoteHint(p.path, width-len(indent))
	}
	hint := indent + "ctrl+g edit the plan · "
	return hint + planPathHint(p.path, width-len(hint))
}

// planFileEdit reports whether a call writes a plan document. Those are the
// harness's own plan saves, which the plan block reprints in full.
func planFileEdit(name, argsJSON string, isPlanFile func(string) bool) bool {
	if isPlanFile == nil || (name != "EditFile" && name != "WriteFile") {
		return false
	}
	a, ok := parseEditArgs(argsJSON)
	if !ok || a.Path == "" {
		return false
	}
	return isPlanFile(a.Path)
}

// planPathHint renders a plan path on this machine: pathTail with the home
// directory abbreviated, which is a claim only a local path can make.
func planPathHint(path string, width int) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(path, home) {
		path = "~" + path[len(home):]
	}
	return pathTail(path, width)
}

// pathTail fits a path into width, dropping the directory when it will not fit:
// the file name is the half that identifies the plan.
func pathTail(path string, width int) string {
	if lipgloss.Width(path) <= width {
		return path
	}
	return "…/" + filepath.Base(path)
}

// feedbackRow draws the typed row: a live field under the cursor, the dim
// placeholder (or dim typed text) when the cursor is elsewhere. It mirrors
// searchField's focused/blurred split without the box, so the row still reads
// as one of the numbered options.
func (p *planReview) feedbackRow(width int) string {
	num := strconv.Itoa(planFeedbackRow+1) + ". "
	indent := planFeedbackIndent()
	if !p.onFeedbackRow() {
		text := p.feedback.Value()
		if text == "" {
			text = planFeedbackPlaceholder
		}
		// Clipped, not wrapped: the row is one line of the pane's height budget
		// however much has been typed into it.
		return dimStyle.Render("  "+num+clip(text, max(width-indent, 1))) + "\n"
	}
	p.feedback.Placeholder = planFeedbackPlaceholder
	p.setFeedbackWidth(width)
	return boldStyle.Render("> "+num) + p.feedback.View() + "\n"
}

// planFeedbackIndent is what the row's "  4. " prefix costs the field.
func planFeedbackIndent() int { return len("  ") + len(strconv.Itoa(planFeedbackRow+1)+". ") }

// setFeedbackWidth sizes the live field. feedbackRow runs against the copy
// footerView renders from, so a width set only there never reaches the model and
// the field never scrolls a note past the end of the row.
func (p *planReview) setFeedbackWidth(width int) {
	p.feedback.SetWidth(max(width-planFeedbackIndent(), 1))
}

// showPlan takes the footer for a plan approval and puts the plan itself in the
// root transcript, where it can be scrolled, searched, and copied.
func (m FSModel) showPlan(msg PlanRequestMsg) (tea.Model, tea.Cmd) {
	if alreadyResolved(msg.Done) {
		msg.Response <- PlanDecision{}
		return m.nextConfirm()
	}
	m.closeSearch()
	// Leave the agent list so ↑/↓/enter drive the prompt, not the switcher.
	m.inAgentList = false
	m.state = statePlanApprove
	m.plan = planReview{
		body:     msg.Plan,
		path:     msg.Path,
		remote:   m.session(rootSessionID).agent.Remote(),
		response: msg.Response,
		done:     msg.Done,
		shownAt:  time.Now(),
		feedback: newPlanFeedbackInput(),
	}
	m.plan.picker.setRows(len(planOptions), func(int) string { return "" })
	m.textarea.Blur()
	owner := m.session(rootSessionID)
	owner.items = append(owner.items, &planItem{plan: msg.Plan})
	owner.assistantOpen = false
	m.follow = true
	m.rebuild()
	return m, nil
}

// replacePlanItem swaps in a plan edited outside pw code, so the transcript
// shows what the user is actually approving.
func (m *FSModel) replacePlanItem(body string) {
	items := m.session(rootSessionID).items
	for _, item := range slices.Backward(items) {
		if p, ok := item.(*planItem); ok {
			p.plan, p.lines = body, nil
			return
		}
	}
}

func (m *FSModel) replyPlan(d PlanDecision) {
	if m.plan.response != nil {
		m.plan.response <- d
		m.plan.response = nil
	}
	m.plan = planReview{}
}

// scrollPlan moves the pane by delta lines and reports that the key was spent.
func (m *FSModel) scrollPlan(delta int) bool {
	m.plan.scroll += delta
	m.plan.clampScroll(m.plan.budget(m.width, m.height))
	return true
}

// planScrollKey applies the keys that move the plan rather than the cursor.
// They stay live while the feedback row is being typed into, so the plan can be
// re-read mid-sentence — except bare home/end, which belong to the field the
// caret is in; ctrl+home/ctrl+end still jump the plan from there.
func (m *FSModel) planScrollKey(key string) bool {
	half := max(m.plan.budget(m.width, m.height)/2, 1)
	switch key {
	case "pgup":
		return m.scrollPlan(-half)
	case "pgdown":
		return m.scrollPlan(half)
	case "home":
		return !m.plan.onFeedbackRow() && m.scrollPlan(-len(m.plan.lines))
	case "end":
		return !m.plan.onFeedbackRow() && m.scrollPlan(len(m.plan.lines))
	case "ctrl+home":
		return m.scrollPlan(-len(m.plan.lines))
	case "ctrl+end":
		return m.scrollPlan(len(m.plan.lines))
	}
	return false
}

func (m FSModel) handlePlanKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	// The pane swaps in asynchronously; a keystroke already travelling toward the
	// composer must not answer a plan the user has not read. Only the answering
	// keys wait out the grace, as under the permission dialog: scrolling and
	// moving the cursor decide nothing, and swallowing them loses input.
	if m.plan.answerKey(key) && m.plan.inGrace() {
		return m, nil
	}
	if m.planScrollKey(key) {
		return m, nil
	}
	// The file open in the editor is the answer being written, so no key here
	// decides anything until it comes back — approving would approve the plan as
	// it stood before the edit. Esc gives up on the editor rather than rejecting
	// the plan, so an editor that never returns cannot strand the prompt.
	if m.plan.editing {
		if key == "esc" {
			m.plan.editing = false
		}
		return m, nil
	}
	// Approving with a note is the field's action, not the cursor's: the hint
	// advertising it is on screen whichever row the cursor sits on.
	if key == "shift+tab" {
		return m.approveWithFeedback()
	}
	// On the typed row every key that is not navigation belongs to the field,
	// mirroring how a picker's search zone claims its keys.
	if m.plan.onFeedbackRow() && !planNavKey(key) {
		var cmd tea.Cmd
		m.plan.feedback, cmd = m.plan.feedback.Update(normalizeRuneKey(msg))
		return m, cmd
	}
	switch applyPlanKey(key, &m.plan.picker.cursor) {
	case planApprove:
		return m.planSelection()
	case planEdit:
		// The path resolves here too, so this would edit a different file.
		if m.plan.remote {
			return m, nil
		}
		cmd, waiting := editPlanCmd(m.plan.path)
		m.plan.editing = waiting
		return m, cmd
	case planCancel:
		return m.keepPlanning("")
	}
	return m, nil
}

// planNavKey reports whether a key drives the prompt itself rather than the
// feedback field. Digits and k/j are deliberately absent: on the typed row they
// are text.
func planNavKey(key string) bool {
	switch key {
	case "up", "down", "enter", "esc", "ctrl+g":
		return true
	}
	return false
}

// planSelection applies the row at the picker cursor, shared by the Enter key
// and a picker click.
func (m FSModel) planSelection() (tea.Model, tea.Cmd) {
	cursor := m.plan.picker.cursor
	if cursor == planFeedbackRow {
		// An empty field is not a rejection; the user is still composing.
		feedback := strings.TrimSpace(m.plan.feedback.Value())
		if feedback == "" {
			return m, nil
		}
		return m.keepPlanning(feedback)
	}
	mode, clear := planApprovalMode(cursor)
	plan, path := m.plan.body, m.plan.path
	if clear {
		// The mode stays plan until the fresh conversation starts. Elevating now
		// would let the model start implementing into a context about to be
		// thrown away.
		m.replyPlan(PlanDecision{Approved: true, Mode: mode, Clear: true, Plan: plan})
		// The clear runs off the update loop, so the restart is pending for as long
		// as it takes the cancelled turn to drain. An interrupt in that window is
		// the user calling the whole thing off.
		m.planRestarting = true
		// Stop the turn rather than asking it to stop. Waiting for the model to
		// end its turn left the session in plan mode whenever it kept calling
		// tools instead — half the time in practice, on more than one model. The
		// conversation is about to be discarded, so it has nothing left to add.
		m.stopTurn(rootSessionID)
		m.restoreTurnView()
		// Every notice this prompt writes goes to the root, where the plan block
		// is: restoreTurnView does not change which window is viewed, so answering
		// over a child would otherwise file the outcome in the child's transcript.
		m.addNoticeTo(m.session(rootSessionID), "  ✓ Plan approved; clearing the conversation to build it", plainStyle)
		m.rebuild()
		// handleClear opens with WaitForTurn, so the cancelled turn drains inside
		// the command rather than on the update loop.
		return m, clearForPlanCmd(m.ctx, m.session(rootSessionID).agent, planClearedMsg{plan: plan, path: path, mode: mode})
	}
	// The root's mode, not the viewed window's: the prompt can be answered over
	// a child's window, where m.agent is that child and setting its mode would
	// narrow the subagent instead of releasing the session.
	m.session(rootSessionID).agent.SetPermissionModeByName(m.ctx, mode)
	m.replyPlan(PlanDecision{Approved: true, Mode: mode, Plan: plan})
	m.restoreTurnView()
	m.addNoticeTo(m.session(rootSessionID), "  ✓ Plan approved; "+mode+" mode", plainStyle)
	m.rebuild()
	return m.nextConfirm()
}

// approveWithFeedback approves the plan and sends the typed note along, so a
// plan that needs one change is built with it instead of costing a whole
// planning round trip. It keeps the conversation: nothing the agent learned
// while planning is worth discarding over a one-line amendment.
func (m FSModel) approveWithFeedback() (tea.Model, tea.Cmd) {
	note := strings.TrimSpace(m.plan.feedback.Value())
	if note == "" {
		return m, nil // nothing to approve with; the key is not a second Enter
	}
	plan := m.plan.body
	// The row under the cursor still decides the grant; only row 1's clearing is
	// dropped, since approving with a note is for keeping the conversation. On
	// the typed row itself there is no row to read, so it approves outright.
	mode := planModeBypass
	if !m.plan.onFeedbackRow() {
		mode, _ = planApprovalMode(m.plan.picker.cursor)
	}
	root := m.session(rootSessionID)
	root.agent.SetPermissionModeByName(m.ctx, mode)
	m.replyPlan(PlanDecision{Approved: true, Mode: mode, Plan: plan, Feedback: note})
	m.restoreTurnView()
	root.items = append(root.items, &userItem{text: note, who: m.agent.Username()})
	root.assistantOpen = false
	m.addNoticeTo(root, "  ✓ Plan approved with a note; "+mode+" mode", plainStyle)
	m.rebuild()
	return m.nextConfirm()
}

// keepPlanning rejects the plan with optional feedback, leaving the session in
// plan mode.
func (m FSModel) keepPlanning(feedback string) (tea.Model, tea.Cmd) {
	// Carry the plan as it now stands: ctrl+g may have rewritten it, and the
	// model would otherwise revise the copy it submitted and save that over the
	// user's edit.
	m.replyPlan(PlanDecision{Feedback: feedback, Plan: m.plan.body})
	m.restoreTurnView()
	root := m.session(rootSessionID)
	if feedback != "" {
		root.items = append(root.items, &userItem{text: feedback, who: m.agent.Username()})
		root.assistantOpen = false
	}
	m.addNoticeTo(root, "  ✗ Plan not approved; still planning", dimStyle)
	m.rebuild()
	return m.nextConfirm()
}

// stopTurn cancels a session's in-flight turn without the interrupt path's UI
// teardown, for a decision that is about to replace the conversation anyway.
func (m *FSModel) stopTurn(id string) {
	s := m.session(id)
	if s == nil || s.cancelTurn == nil {
		return
	}
	s.cancelTurn()
	s.cancelTurn = nil
}

// planClearedMsg is an approved plan on its way to the cleared conversation it
// will be built in, carrying the /clear's outcome.
type planClearedMsg struct {
	plan string
	path string
	mode string
	err  error
}

// clearForPlanCmd runs the clear off the update loop: it waits on the turn
// goroutine, which would freeze the UI if it ran inline.
func clearForPlanCmd(ctx context.Context, agent AgentRunner, msg planClearedMsg) tea.Cmd {
	return func() tea.Msg {
		_, msg.err = agent.HandleSlashCommand(ctx, "clear", "")
		return msg
	}
}

// startPlanImplementation restarts the conversation from the approved plan.
func (m FSModel) startPlanImplementation(msg planClearedMsg) (tea.Model, tea.Cmd) {
	if !m.planRestarting {
		return m, nil // interrupted while the clear was draining
	}
	m.planRestarting = false
	if msg.err != nil {
		m.addNotice("Error: "+msg.err.Error(), errorStyle)
		m.rebuild()
		return m, nil
	}
	m.resetImages()
	m.clearSelection()
	m.resetToRootSession(true)
	m.appendBanner(m.cur())
	m.agent.SetPermissionModeByName(m.ctx, msg.mode)
	m.follow = true
	prompt := "Implement this approved plan. It is saved at " + msg.path + ", so keep that file current as the work changes it.\n\n" + msg.plan
	model, cmd := m.startTurn("Implement the approved plan ("+msg.path+")", promptSpec{text: prompt}, nil)
	// Repaint like /clear does: the transcript it was drawn over is gone, and the
	// editor ctrl+g may have run leaves its own writes on the screen.
	return model, tea.Batch(clearStrayWrites(), cmd)
}

// planRowAtY maps a screen row to a plan option index. The offset comes from
// the pane itself, so a click can never land on a row other than the one drawn.
func (m FSModel) planRowAtY(y int) (int, bool) {
	line := m.vp.Height() + m.plan.optionsTopOffset(m.width, m.height)
	for i := range planOptions {
		h := planRowHeight(i, m.width)
		if y >= line && y < line+h {
			return i, true
		}
		line += h
	}
	return 0, false
}

// planEditedMsg carries the plan back after the external editor exits.
type planEditedMsg struct {
	plan string
	err  error
}

// guiEditors need a wait flag, or they return immediately and the TUI resumes
// over an editor the user is still typing in.
var guiEditors = map[string]string{"code": "--wait", "cursor": "--wait", "codium": "--wait", "windsurf": "--wait", "subl": "--wait", "zed": "--wait"}

// planEditorArgv resolves the command that opens path for editing, preferring
// the user's configured editor, and reports whether it is a GUI editor. It
// returns nil when there is nothing to run.
func planEditorArgv(path string) (argv []string, gui bool) {
	argv = strings.Fields(env.Editor())
	if len(argv) == 0 {
		for _, candidate := range []string{"code", "vim", "vi", "nano"} {
			if _, err := exec.LookPath(candidate); err == nil {
				argv = []string{candidate}
				break
			}
		}
	}
	if len(argv) == 0 {
		return nil, false
	}
	flag, gui := guiEditors[filepath.Base(argv[0])]
	if gui && !slices.Contains(argv, flag) {
		argv = append(argv, flag)
	}
	return append(argv, path), gui
}

// editPlanCmd opens the plan file and reads it back so an edit made in the
// editor is what gets approved. It reports whether the TUI stays on screen for
// the edit: a GUI editor never touches the terminal, so releasing it would only
// blank the plan the user opened the editor to revise.
var editPlanCmd = func(path string) (tea.Cmd, bool) {
	if path == "" {
		return func() tea.Msg {
			return planEditedMsg{err: errors.New("the plan has no file to edit")}
		}, false
	}
	argv, gui := planEditorArgv(path)
	if argv == nil {
		return func() tea.Msg {
			return planEditedMsg{err: errors.New("no editor found; set $EDITOR to edit the plan")}
		}, false
	}
	edited := func(err error) tea.Msg {
		if err != nil {
			return planEditedMsg{err: err}
		}
		body, readErr := os.ReadFile(path)
		return planEditedMsg{plan: string(body), err: readErr}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if !gui {
		return tea.ExecProcess(cmd, edited), false
	}
	// The frame stays live, so the child gets no terminal at all: stdin and
	// stdout left nil are /dev/null, and stderr is kept for the error message
	// rather than written over the plan.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	return func() tea.Msg {
		err := cmd.Run()
		if err != nil && stderr.Len() > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
		}
		return edited(err)
	}, true
}
