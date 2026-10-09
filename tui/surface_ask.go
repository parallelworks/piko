package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const askChatLabel = "Chat about this"

type askPrompt struct {
	req      AskUserRequestMsg
	picker   picker
	selected map[int]bool
	answer   typedRow // "Write my own answer…", or the only row of a question with no options
	width    int
	waiting  int
}

type askAnsweredMsg struct{ question, answer string }

func newAskPrompt(req AskUserRequestMsg) *askPrompt {
	a := &askPrompt{req: req, selected: map[int]bool{}, answer: newAskAnswerRow(len(req.Options))}
	a.picker.setRows(askRows(len(req.Options)), func(int) string { return "" })
	return a
}

func (a *askPrompt) resolved() <-chan struct{} { return a.req.Done }
func (a *askPrompt) session() string           { return rootSessionID }
func (a *askPrompt) chain() string             { return "" }
func (a *askPrompt) keepsTranscriptLive()      {}
func (a *askPrompt) notesToRoot()              {}
func (a *askPrompt) bindings() []key.Binding   { return askKeys.all() }

func (a *askPrompt) answerKey(msg tea.KeyPressMsg) bool {
	return key.Matches(msg, askKeys.choose, askKeys.cancel)
}

// cancel sends nothing: the stopped turn resolves the question, and "dismissed" invites a re-ask.
func (a *askPrompt) cancel() {}

func (a *askPrompt) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case promptsWaitingMsg:
		a.waiting = msg.n
	case tea.KeyPressMsg:
		return a.key(msg)
	}
	return surfaceResult{}, nil
}

func (a *askPrompt) key(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	if key.Matches(msg, askKeys.page) {
		return surfaceResult{page: msg.String()}, nil
	}
	if row := a.typedRow(); row != nil {
		switch {
		case key.Matches(msg, askKeys.choose):
			// An empty row is an answer still being written.
			if text := row.value(); text != "" {
				return a.decide(AskAnswer{Text: text})
			}
			return surfaceResult{}, nil
		case !row.navKey(msg.String()):
			return surfaceResult{}, row.update(msg)
		}
	}
	switch {
	case key.Matches(msg, askKeys.up):
		a.picker.moveUp()
	case key.Matches(msg, askKeys.down):
		a.picker.moveDown()
	case key.Matches(msg, askKeys.toggle):
		if a.req.MultiSelect && a.picker.cursor < len(a.req.Options) {
			a.selected[a.picker.cursor] = !a.selected[a.picker.cursor]
		}
	case key.Matches(msg, askKeys.pick):
		if i := int(msg.String()[0] - '1'); i < a.picker.count {
			a.picker.cursor = i
		}
	case key.Matches(msg, askKeys.cancel):
		return a.interrupt()
	case key.Matches(msg, askKeys.choose):
		return a.choose()
	}
	return surfaceResult{}, nil
}

func (a *askPrompt) interrupt() (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true, intent: stopPromptOwnerMsg{session: rootSessionID}}, nil
}

func (a *askPrompt) paste(text string) (surfaceResult, tea.Cmd) {
	if row := a.typedRow(); row != nil {
		return surfaceResult{}, row.update(tea.PasteMsg{Content: text})
	}
	return surfaceResult{}, nil
}

// mouse takes a wheel over the question, so the transcript behind it doesn't scroll.
func (a *askPrompt) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	if _, wheel := msg.(tea.MouseWheelMsg); wheel {
		return surfaceResult{}, nil, row >= 0
	}
	i, hit := a.rowAt(row)
	switch e := msg.(type) {
	case tea.MouseMotionMsg:
		// Keys on a typed row are text, so a drifting pointer must not hand them to the list.
		if hit && a.typedRow() == nil {
			a.picker.cursor = i
		}
	case tea.MouseClickMsg:
		if !hit || e.Mouse().Button != tea.MouseLeft {
			break
		}
		a.picker.cursor = i
		// A typed row sends on Enter only, so clicking into a half-written answer keeps it.
		if a.typedRow() == nil {
			res, cmd := a.choose()
			return res, cmd, true
		}
	}
	return surfaceResult{}, nil, true
}

func (a *askPrompt) choose() (surfaceResult, tea.Cmd) {
	options := a.req.Options
	if a.picker.cursor == len(options)+1 {
		return a.decide(AskAnswer{Chat: true})
	}
	if !a.req.MultiSelect {
		return a.decide(AskAnswer{Text: options[a.picker.cursor].Label})
	}
	var labels []string
	for i, opt := range options {
		if a.selected[i] {
			labels = append(labels, opt.Label)
		}
	}
	if len(labels) == 0 {
		labels = append(labels, options[a.picker.cursor].Label)
	}
	return a.decide(AskAnswer{Text: strings.Join(labels, ", ")})
}

func (a *askPrompt) decide(answer AskAnswer) (surfaceResult, tea.Cmd) {
	if a.req.Response != nil {
		a.req.Response <- answer
	}
	text := answer.Text
	if answer.Chat {
		text = askChatLabel
	}
	return surfaceResult{close: true, intent: askAnsweredMsg{question: a.req.Question, answer: text}}, nil
}

func (a *askPrompt) typedRow() *typedRow {
	if a.picker.cursor == len(a.req.Options) {
		return &a.answer
	}
	return nil
}

func (a *askPrompt) header() string {
	if a.req.Header == "" {
		return "Question"
	}
	return a.req.Header
}

func (a *askPrompt) hint() string {
	switch {
	case len(a.req.Options) == 0:
		return "enter submit · esc interrupt"
	case a.typedRow() != nil:
		return "↑/↓ move · enter submit · esc interrupt"
	case a.req.MultiSelect:
		return "↑/↓ move · space toggle · enter confirm · esc interrupt"
	default:
		return "↑/↓ move · enter select · esc interrupt"
	}
}

func (a *askPrompt) view(width, _ int) string {
	a.width = width
	cursor := a.picker.cursor
	var b strings.Builder
	b.WriteString("\n" + boldStyle.Render(wrapPanelText(a.req.Question, width, 0)) + "\n\n")
	for i, opt := range a.req.Options {
		b.WriteString(askOptionRow(i, cursor, opt.Label, opt.Description, a.req.MultiSelect, a.selected[i], width))
	}
	b.WriteString(a.answer.view(cursor == len(a.req.Options), width))
	if len(a.req.Options) > 0 {
		b.WriteString(ruleLine(width) + "\n")
		b.WriteString(askOptionRow(len(a.req.Options)+1, cursor, askChatLabel, "", false, false, width))
	}
	// Below the rows, so the mouse's row math never counts it.
	if a.waiting > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("  (%d more request(s) waiting)", a.waiting)) + "\n")
	}
	return strings.TrimSuffix(panelView(a.header(), b.String()+"\n", a.hint(), width), "\n")
}

// rowAt must mirror view's layout.
func (a *askPrompt) rowAt(y int) (int, bool) {
	// Above the options: the rule, the header and the question, each with a blank line after it.
	line := 4 + lipgloss.Height(wrapPanelText(a.header(), a.width, 0)) + lipgloss.Height(wrapPanelText(a.req.Question, a.width, 0))
	hit := func(h int) bool { return y >= line && y < line+h }
	for i, opt := range a.req.Options {
		h := askOptionHeight(opt.Label, opt.Description, a.width, askIndent(i, a.req.MultiSelect))
		if hit(h) {
			return i, true
		}
		line += h
	}
	own := len(a.req.Options)
	h := a.answer.height(a.picker.cursor == own)
	if hit(h) {
		return own, true
	}
	if own == 0 {
		return 0, false // a question with no options has no chat row
	}
	line += h + 1 // and the rule before the chat option
	if hit(askOptionHeight(askChatLabel, "", a.width, askIndent(own+1, false))) {
		return own + 1, true
	}
	return 0, false
}

// askRows counts a question's rows: its options, its own-answer row and the chat option, or one typed row alone.
func askRows(options int) int {
	if options == 0 {
		return 1
	}
	return options + 2
}

func newAskAnswerRow(options int) typedRow {
	if options == 0 {
		return newTypedRow("", "Type your answer…")
	}
	return newTypedRow(fmt.Sprintf("%d. ", options+1), "Write my own answer…")
}

// askIndent is where an option's wrapped lines hang: past its cursor column, number and checkbox.
func askIndent(i int, multiSelect bool) int {
	indent := len("  ") + len(fmt.Sprintf("%d. ", i+1))
	if multiSelect {
		indent += len("[ ] ")
	}
	return indent
}

// askOptionHeight is the lines askOptionRow draws for an option, which the mouse's row math sums.
func askOptionHeight(label, desc string, width, indent int) int {
	h := lipgloss.Height(wrapPanelText(label, width, indent))
	if desc != "" {
		h += lipgloss.Height(wrapPanelText(desc, width, indent))
	}
	return h
}

func askOptionRow(i, cursor int, label, desc string, multiSelect, checked bool, width int) string {
	prefix := "  "
	if i == cursor {
		prefix = "> "
	}
	num := fmt.Sprintf("%d. ", i+1)
	box := ""
	if multiSelect {
		if checked {
			box = "[x] "
		} else {
			box = "[ ] "
		}
	}
	indent := len(prefix) + len(num) + len(box)
	line := prefix + num + box + wrapPanelText(label, width, indent)
	if i == cursor {
		line = boldStyle.Render(prefix+num+box) + wrapUnderlined(label, width, indent)
	}
	out := line + "\n"
	if desc != "" {
		pad := strings.Repeat(" ", indent)
		out += dimStyle.Render(pad+wrapPanelText(desc, width, indent)) + "\n"
	}
	return out
}
