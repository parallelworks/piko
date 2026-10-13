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

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/internal/env"
)

var (
	planModeAuto   = permissions.ModeAuto.String()
	planModeAccept = permissions.ModeAcceptEdits.String()
)

const planTitle = "Ready to code?"

const planIntro = "Here is the plan:"

// planQuestion fits in 80 columns, so it takes one row on a narrow terminal.
const planQuestion = "The agent has a plan ready to execute. Would you like to proceed?"

// planFeedbackHint shows whatever row the cursor is on, so ↑/↓ never changes the pane's height.
const planFeedbackHint = "shift+tab to approve with this feedback"

const planFeedbackPlaceholder = "Tell the agent what to change"

const planEditingHint = "  ⋯ waiting for the editor · esc to stop waiting"

var planOptions = []string{
	"Yes, clear context and use auto mode",
	"Yes, use auto mode",
	"Yes, auto-accept edits",
	planFeedbackPlaceholder,
}

var planFeedbackRow = len(planOptions) - 1

const (
	// planFixedRows is the top rule, a blank, the rule over the options, a blank and the hint line.
	planFixedRows = 5
	// planMinWindow is the smallest plan window that keeps the question and the shift+tab hint.
	planMinWindow = 3
)

type planModeSetter interface {
	SetPermissionModeByName(ctx context.Context, mode string)
}

type planPrompt struct {
	req                   PlanRequestMsg
	ctx                   context.Context
	modes                 planModeSetter
	body                  string
	remote                bool
	lines                 []string // body rendered to width; rebuilt when width is 0
	width                 int
	scroll                int
	picker                picker
	feedback              typedRow
	editing               bool // a GUI editor holds the plan file
	viewWidth, viewHeight int
	waiting               int
}

type planShownMsg struct{ plan string }

type planDecidedMsg struct {
	note    string
	outcome string
	style   lipgloss.Style
}

type planRevisedMsg struct {
	plan   string
	notice string
	style  lipgloss.Style
}

func newPlanPrompt(ctx context.Context, req PlanRequestMsg, modes planModeSetter, remote bool) *planPrompt {
	p := &planPrompt{req: req, ctx: ctx, modes: modes, body: req.Plan, remote: remote, feedback: newPlanFeedbackRow()}
	p.picker.setRows(len(planOptions), func(int) string { return "" })
	return p
}

func newPlanFeedbackRow() typedRow {
	return newTypedRow(strconv.Itoa(planFeedbackRow+1)+". ", planFeedbackPlaceholder)
}

func (p *planPrompt) resolved() <-chan struct{} { return p.req.Done }
func (p *planPrompt) session() string           { return rootSessionID }
func (p *planPrompt) chain() string             { return "" }
func (p *planPrompt) notesToRoot()              {}

// cancel sends nothing: the stopped turn resolves the plan.
func (p *planPrompt) cancel() {}

func (p *planPrompt) answerKey(msg tea.KeyPressMsg) bool {
	if key.Matches(msg, planKeys.pick) {
		return !p.onFeedbackRow()
	}
	return key.Matches(msg, planKeys.choose, planKeys.cancel, planKeys.withNote)
}

func (p *planPrompt) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case promptsWaitingMsg:
		p.waiting = msg.n
	case promptShownMsg:
		return surfaceResult{intent: planShownMsg{plan: p.body}}, nil
	case fsReflowMsg:
		// The cache drops on the settled tick, not on every drag width.
		p.width = 0
	case planEditedMsg:
		return p.edited(msg), nil
	case tea.KeyPressMsg:
		return p.key(msg)
	}
	return surfaceResult{}, nil
}

func (p *planPrompt) key(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	if p.scrollKey(msg) {
		return surfaceResult{}, nil
	}
	// The editor is still changing the plan; esc stops waiting rather than rejecting it.
	if p.editing {
		if key.Matches(msg, planKeys.cancel) {
			p.editing = false
		}
		return surfaceResult{}, nil
	}
	// From any row, as its hint shows whatever the cursor is on.
	if key.Matches(msg, planKeys.withNote) {
		return p.approveWithNote()
	}
	if p.onFeedbackRow() && !p.navKey(msg) {
		return surfaceResult{}, p.feedback.update(msg)
	}
	switch {
	case key.Matches(msg, planKeys.pick):
		if i := int(msg.String()[0] - '1'); i < len(planOptions) {
			p.picker.cursor = i
		}
	case key.Matches(msg, planKeys.up):
		p.picker.cursor = max(p.picker.cursor-1, 0)
	case key.Matches(msg, planKeys.down):
		p.picker.cursor = min(p.picker.cursor+1, len(planOptions)-1)
	case key.Matches(msg, planKeys.edit):
		// A remote session's path can name a different file here.
		if p.remote {
			return surfaceResult{}, nil
		}
		cmd, waiting := editPlanCmd(p.req.Path, func(e planEditedMsg) tea.Msg {
			e.pane = p
			return e
		})
		p.editing = waiting
		return surfaceResult{}, cmd
	case key.Matches(msg, planKeys.cancel):
		return p.keepPlanning("")
	case key.Matches(msg, planKeys.choose):
		return p.choose()
	}
	return surfaceResult{}, nil
}

func (p *planPrompt) navKey(msg tea.KeyPressMsg) bool {
	return key.Matches(msg, planKeys.edit) || p.feedback.navKey(msg.String())
}

// scrollKey works from the typed row too, bar home and end, so the plan can be re-read mid-note.
func (p *planPrompt) scrollKey(msg tea.KeyPressMsg) bool {
	if p.onFeedbackRow() && key.Matches(msg, planKeys.fieldEnds) {
		return false
	}
	switch {
	case key.Matches(msg, planKeys.pageUp):
		p.scrollBy(-max(p.rows()/2, 1))
	case key.Matches(msg, planKeys.pageDown):
		p.scrollBy(max(p.rows()/2, 1))
	case key.Matches(msg, planKeys.top):
		p.scrollBy(-len(p.lines))
	case key.Matches(msg, planKeys.bottom):
		p.scrollBy(len(p.lines))
	default:
		return false
	}
	return true
}

func (p *planPrompt) scrollBy(delta int) {
	p.scroll += delta
	p.clampScroll(p.rows())
}

func (p *planPrompt) rows() int { return p.budget(p.viewWidth, p.viewHeight) }

func (p *planPrompt) interrupt() (surfaceResult, tea.Cmd) {
	if p.req.Response != nil {
		p.req.Response <- PlanDecision{}
	}
	return surfaceResult{close: true, intent: stopPromptOwnerMsg{session: rootSessionID}}, nil
}

func (p *planPrompt) paste(text string) (surfaceResult, tea.Cmd) {
	if p.onFeedbackRow() {
		return surfaceResult{}, p.feedback.update(tea.PasteMsg{Content: text})
	}
	return surfaceResult{}, nil
}

func (p *planPrompt) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	if wheel, ok := msg.(tea.MouseWheelMsg); ok {
		switch wheel.Mouse().Button {
		case tea.MouseWheelUp:
			p.scrollBy(-wheelStep)
		case tea.MouseWheelDown:
			p.scrollBy(wheelStep)
		}
		return surfaceResult{}, nil, true
	}
	if p.editing {
		return surfaceResult{}, nil, true
	}
	i, hit := p.rowAt(row)
	switch e := msg.(type) {
	case tea.MouseMotionMsg:
		// Keys on a typed row are text, so a drifting pointer never moves the cursor onto it or off it.
		if hit && !p.onFeedbackRow() && i != planFeedbackRow {
			p.picker.cursor = i
		}
	case tea.MouseClickMsg:
		if !hit || e.Mouse().Button != tea.MouseLeft {
			break
		}
		p.picker.cursor = i
		// A typed row sends on Enter only, so clicking into a half-written note keeps it.
		if !p.onFeedbackRow() {
			res, cmd := p.choose()
			return res, cmd, true
		}
	}
	return surfaceResult{}, nil, true
}

func (p *planPrompt) choose() (surfaceResult, tea.Cmd) {
	if p.onFeedbackRow() {
		// An empty field is not a rejection; the user is still composing.
		if note := p.feedback.value(); note != "" {
			return p.keepPlanning(note)
		}
		return surfaceResult{}, nil
	}
	if p.picker.cursor == 0 {
		// The mode rides the restart: it belongs to the conversation the plan builds.
		return p.decide(PlanDecision{Approved: true, Mode: planModeAuto, Clear: true, Plan: p.body},
			planDecidedMsg{outcome: "  ✓ Plan approved; clearing the conversation to build it", style: plainStyle})
	}
	mode := planModeAuto
	if p.picker.cursor == 2 {
		mode = planModeAccept
	}
	p.modes.SetPermissionModeByName(p.ctx, mode)
	return p.decide(PlanDecision{Approved: true, Mode: mode, Plan: p.body},
		planDecidedMsg{outcome: "  ✓ Plan approved; " + mode + " mode", style: plainStyle})
}

func (p *planPrompt) approveWithNote() (surfaceResult, tea.Cmd) {
	note := p.feedback.value()
	if note == "" {
		return surfaceResult{}, nil // nothing to approve with; the key is not a second Enter
	}
	// Never clears, even from row 1: a one-line amendment isn't worth the conversation.
	p.modes.SetPermissionModeByName(p.ctx, planModeAuto)
	return p.decide(PlanDecision{Approved: true, Mode: planModeAuto, Plan: p.body, Feedback: note},
		planDecidedMsg{note: note, outcome: "  ✓ Plan approved with a note; " + planModeAuto + " mode", style: plainStyle})
}

func (p *planPrompt) keepPlanning(feedback string) (surfaceResult, tea.Cmd) {
	// ctrl+g may have rewritten the plan; the agent would otherwise save its own copy over the edit.
	return p.decide(PlanDecision{Feedback: feedback, Plan: p.body},
		planDecidedMsg{note: feedback, outcome: "  ✗ Plan not approved; still planning", style: dimStyle})
}

func (p *planPrompt) decide(d PlanDecision, outcome planDecidedMsg) (surfaceResult, tea.Cmd) {
	if p.req.Response != nil {
		p.req.Response <- d
	}
	return surfaceResult{close: true, intent: outcome}, nil
}

func (p *planPrompt) edited(msg planEditedMsg) surfaceResult {
	p.editing = false
	body := strings.TrimSpace(msg.plan)
	switch {
	case msg.err != nil:
		return surfaceResult{intent: planRevisedMsg{notice: "Error: " + msg.err.Error(), style: errorStyle}}
	case body == "":
		return surfaceResult{intent: planRevisedMsg{notice: "  The plan file is empty; keeping the plan as it was", style: dimStyle}}
	case body == strings.TrimSpace(p.body):
		return surfaceResult{}
	}
	p.body = body
	p.width, p.scroll = 0, 0
	return surfaceResult{intent: planRevisedMsg{plan: body, notice: "  Plan updated from " + p.req.Path, style: dimStyle}}
}

func (p *planPrompt) optionRows(width int, withHint bool) int {
	rows := 0
	if withHint {
		rows++
	}
	for i := range planOptions {
		rows += p.rowHeight(i, width)
	}
	return rows
}

// rowHeight serves both the click hit-test and the height budget, so a click lands on the row drawn.
func (p *planPrompt) rowHeight(i, width int) int {
	if i == planFeedbackRow {
		return p.feedback.height(p.onFeedbackRow())
	}
	return askOptionHeight(planOptions[i], "", width, askIndent(i, false))
}

// chromeRows' explain is whether the question and the shift+tab hint fit.
func (p *planPrompt) chromeRows(width, height int) (rows int, explain bool) {
	fixed := planFixedRows
	if p.waiting > 0 {
		fixed++
	}
	explain = height <= 0 || height >= fixed+p.optionRows(width, true)+planQuestionRows(width)+planMinWindow
	rows = fixed + p.optionRows(width, explain)
	if explain {
		rows += planQuestionRows(width)
	}
	return rows, explain
}

func (p *planPrompt) budget(width, height int) int {
	if height <= 0 {
		return 15
	}
	rows, _ := p.chromeRows(width, height)
	return max(height-rows, 1)
}

// planQuestionRows counts the question and its blanks; its rule, drawn either way, is in planFixedRows.
func planQuestionRows(width int) int {
	return lipgloss.Height(wrapPanelText(planQuestion, width, 0)) + 2
}

func planQuestionRule(width int) string {
	return panelRuleStyle.Render(strings.Repeat("─", max(width, 1)))
}

func (p *planPrompt) render(width int) {
	if p.width != 0 {
		return
	}
	w := max(width-2, 20)
	body := strings.TrimRight(RenderMarkdown(p.body, w), "\n")
	// One entry per screen row, a wrapped title too, or the window miscounts.
	head := boldStyle.Render(wrapPanelText(planTitle, width, 0)) + "\n\n" + planIntro + "\n" + ruleLine(width)
	p.lines = strings.Split(head+"\n"+body, "\n")
	p.width = w
}

// clampScroll's +1 leaves a row for the ↑ marker, which the window draws inside its rows.
func (p *planPrompt) clampScroll(rows int) {
	limit := 0
	if len(p.lines) > rows {
		limit = len(p.lines) - rows + 1
	}
	p.scroll = min(max(p.scroll, 0), limit)
}

// optionsTopOffset measures the window, as a short plan draws fewer rows than its budget.
func (p *planPrompt) optionsTopOffset(width, height int) int {
	p.render(width)
	start, end, above, below := p.window(p.budget(width, height))
	_, explain := p.chromeRows(width, height)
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

func (p *planPrompt) rowAt(y int) (int, bool) {
	line := p.optionsTopOffset(p.viewWidth, p.viewHeight)
	for i := range planOptions {
		h := p.rowHeight(i, p.viewWidth)
		if y >= line && y < line+h {
			return i, true
		}
		line += h
	}
	return 0, false
}

// window's markers take rows from the plan, so the options hold still as it scrolls.
func (p *planPrompt) window(rows int) (start, end int, above, below bool) {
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

func (p *planPrompt) onFeedbackRow() bool { return p.picker.cursor == planFeedbackRow }

func (p *planPrompt) view(width, height int) string {
	p.viewWidth, p.viewHeight = width, height
	// Before the budget: the row's width sets its height.
	if p.onFeedbackRow() {
		p.feedback.setWidth(width)
	}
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
	_, explain := p.chromeRows(width, height)
	if explain {
		b.WriteString("\n" + planQuestionRule(width) + "\n")
		b.WriteString(wrapPanelText(planQuestion, width, 0) + "\n\n")
	} else {
		b.WriteString(ruleLine(width) + "\n")
	}
	for i, opt := range planOptions {
		if i == planFeedbackRow {
			b.WriteString(p.feedback.view(p.onFeedbackRow(), width))
			if explain {
				b.WriteString(dimStyle.Render(strings.Repeat(" ", askIndent(i, false))+planFeedbackHint) + "\n")
			}
			continue
		}
		b.WriteString(askOptionRow(i, p.picker.cursor, opt, "", false, false, width))
	}
	// Below the rows, so the mouse's row math never counts it.
	b.WriteString(waitingLine(p.waiting))
	if hint := p.hintLine(width); hint != "" {
		b.WriteString("\n" + dimStyle.Render(ansi.Truncate(hint, max(width, 1), "…")) + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func (p *planPrompt) hintLine(width int) string {
	if p.editing {
		return planEditingHint
	}
	path := p.req.Path
	if path == "" {
		return ""
	}
	const indent = "  "
	if p.remote {
		return indent + planRemoteHint(path, width-len(indent))
	}
	hint := indent + "ctrl+g edit the plan · "
	return hint + planPathHint(path, width-len(hint))
}

// planFileEdit reports the harness's own plan saves, which the plan block reprints in full.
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

func planPathHint(path string, width int) string {
	return pathTail(homePath(path), width)
}

func pathTail(path string, width int) string {
	if lipgloss.Width(path) <= width {
		return path
	}
	return "…/" + filepath.Base(path)
}

type planEditedMsg struct {
	plan   string
	err    error
	opened string      // the file /plan open handed over; "" for the pane's ctrl+g
	pane   *planPrompt // whose ctrl+g opened the editor; a later plan must not take its edit
}

// guiEditors return at once without their wait flag, while the file is still open.
var guiEditors = map[string]string{"code": "--wait", "cursor": "--wait", "codium": "--wait", "windsurf": "--wait", "subl": "--wait", "zed": "--wait"}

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

// editPlanCmd also reports whether the TUI stays up: a GUI editor never needs the terminal.
var editPlanCmd = func(path string, reply func(planEditedMsg) tea.Msg) (tea.Cmd, bool) {
	if path == "" {
		return func() tea.Msg {
			return reply(planEditedMsg{err: errors.New("the plan has no file to edit")})
		}, false
	}
	argv, gui := planEditorArgv(path)
	if argv == nil {
		return func() tea.Msg {
			return reply(planEditedMsg{err: errors.New("no editor found; set $EDITOR to edit the plan")})
		}, false
	}
	edited := func(err error) tea.Msg {
		if err != nil {
			return reply(planEditedMsg{err: err})
		}
		body, readErr := os.ReadFile(path)
		return reply(planEditedMsg{plan: string(body), err: readErr})
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if !gui {
		return tea.ExecProcess(cmd, edited), false
	}
	// The TUI keeps the terminal, so stderr is kept for the error rather than drawn over the plan.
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
