package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

const askChatLabel = "Chat about this"

// askNotesOnly stands in for the answer to a question the user gave only notes.
const askNotesOnly = "(notes only)"

// askPillWidth caps a header's pill, so one long header can't push the rest off the strip.
const askPillWidth = 48

// askPrompt asks one question as a list, or several as pages behind a strip of their headers, with a review page last.
type askPrompt struct {
	req       AskUserRequestMsg
	questions []*askQuestion
	active    int // the page shown; len(questions) is the review
	review    picker
	strip     tabStrip
	width     int
	waiting   int
	selection askSelection
}

type askQuestion struct {
	AskQuestion              // as asked, so an answer names its labels as the model wrote them
	shown        AskQuestion // as drawn and measured
	picker       picker
	selected     map[int]bool
	answer       typedRow // "Write my own answer…", or the only row of a question with no options
	notes        typedRow // a preview question's notes, opened with n
	editingNotes bool
	moved        bool                        // the cursor left the row it started on, so enter in the notes picks where it is
	given        serverapi.AskQuestionAnswer // a single-select question's answer; a multi-select one's is its ticks
	confirmLabel string                      // a multi-select question's Next, or Submit on the last question
	layout       previewLayout               // where the last view drew a preview question's rows
}

type askAnsweredMsg struct{ lines []askAnswerLine }

func newAskPrompt(req AskUserRequestMsg) *askPrompt {
	a := &askPrompt{req: req}
	for i, q := range req.Questions {
		page := &askQuestion{AskQuestion: q, shown: shownQuestion(q), selected: map[int]bool{}, answer: newAskAnswerRow(q), notes: newNotesRow(), confirmLabel: "Next"}
		if i == len(req.Questions)-1 {
			page.confirmLabel = "Submit"
		}
		page.picker.setRows(page.rows(), func(int) string { return "" })
		a.questions = append(a.questions, page)
	}
	a.review.setRows(len(askReviewChoices), func(int) string { return "" })
	return a
}

var askReviewChoices = []string{"Submit answers", "Cancel"}

const askReviewCancel = 1

func (a *askPrompt) resolved() <-chan struct{} { return a.req.Done }
func (a *askPrompt) session() string           { return rootSessionID }
func (a *askPrompt) chain() string             { return "" }
func (a *askPrompt) keepsTranscriptLive()      {}
func (a *askPrompt) notesToRoot()              {}

func (a *askPrompt) answerKey(msg tea.KeyPressMsg) bool {
	if key.Matches(msg, askKeys.notes) {
		return !a.onReview() && a.questions[a.active].typedRow() == nil
	}
	return key.Matches(msg, askKeys.choose, askKeys.cancel)
}

// cancel sends nothing: the stopped turn resolves the question, and "dismissed" invites a re-ask.
func (a *askPrompt) cancel() {}

func (a *askPrompt) tabbed() bool   { return len(a.questions) > 1 }
func (a *askPrompt) onReview() bool { return a.active == len(a.questions) }

func (a *askPrompt) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case promptsWaitingMsg:
		a.waiting = msg.n
	case tea.KeyPressMsg:
		a.clearMouseSelection()
		return a.key(msg)
	}
	return surfaceResult{}, nil
}

func (a *askPrompt) key(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	if key.Matches(msg, askKeys.page) {
		return surfaceResult{page: msg.String()}, nil
	}
	if a.tabbed() {
		pages := len(a.questions) + 1
		switch {
		case key.Matches(msg, panelKeys.next):
			a.active = (a.active + 1) % pages
			return surfaceResult{}, nil
		case key.Matches(msg, panelKeys.prev):
			a.active = (a.active + pages - 1) % pages
			return surfaceResult{}, nil
		}
	}
	if a.onReview() {
		return a.reviewKey(msg)
	}
	q := a.questions[a.active]
	if q.editingNotes {
		return a.notesKey(q, msg)
	}
	if row := q.typedRow(); row != nil {
		switch {
		case key.Matches(msg, askKeys.choose) && q.confirmRow() >= 0:
			// The text ticks the row, so enter only goes on to confirm the ticks.
			q.picker.cursor = q.confirmRow()
			return surfaceResult{}, nil
		case key.Matches(msg, askKeys.choose):
			// An empty row is an answer still being written.
			if text := row.value(); text != "" {
				if !q.MultiSelect {
					q.given = serverapi.AskQuestionAnswer{Text: text}
				}
				return a.next()
			}
			return surfaceResult{}, nil
		case !row.navKey(msg.String()):
			return surfaceResult{}, row.update(msg)
		}
	}
	start := q.picker.cursor
	switch {
	case key.Matches(msg, askKeys.up):
		q.picker.moveUp()
	case key.Matches(msg, askKeys.down):
		q.picker.moveDown()
	case key.Matches(msg, askKeys.toggle):
		if q.MultiSelect && q.picker.cursor < len(q.Options) {
			q.selected[q.picker.cursor] = !q.selected[q.picker.cursor]
		}
	case key.Matches(msg, askKeys.pick):
		if i := q.numberedRow(int(msg.String()[0] - '1')); i < q.picker.count {
			q.picker.cursor = i
		}
	case key.Matches(msg, askKeys.notes):
		q.openNotes()
	case key.Matches(msg, askKeys.cancel):
		return a.interrupt()
	case key.Matches(msg, askKeys.choose):
		return a.choose()
	}
	q.moved = q.moved || q.picker.cursor != start
	return surfaceResult{}, nil
}

// notesKey types into a preview question's notes: esc closes them and keeps the text, and enter answers.
func (a *askPrompt) notesKey(q *askQuestion, msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, askKeys.cancel):
		q.editingNotes = false
	case key.Matches(msg, askKeys.choose):
		q.editingNotes = false
		return a.answerWithNotes(q)
	case !q.notes.navKey(msg.String()):
		return surfaceResult{}, q.notes.update(msg)
	}
	return surfaceResult{}, nil
}

// answerWithNotes answers from the notes: given some, with the option the cursor moved to, else an earlier pick, else the notes alone.
func (a *askPrompt) answerWithNotes(q *askQuestion) (surfaceResult, tea.Cmd) {
	switch notes := q.notes.value(); {
	case notes != "" && q.moved:
		q.given = serverapi.AskQuestionAnswer{Picked: []string{q.Options[q.picker.cursor].Label}}
	case notes == "" && len(q.given.Picked) == 0:
		return surfaceResult{}, nil
	}
	return a.next()
}

// openNotes opens a single-select question's notes from an option, never from the own-answer or chat row.
func (q *askQuestion) openNotes() {
	q.editingNotes = q.TakesNotes() && q.picker.cursor < len(q.Options)
}

// clickNotes opens the notes on the option under the cursor, or on the last option from a row past them.
func (q *askQuestion) clickNotes() {
	q.moveTo(min(q.picker.cursor, len(q.Options)-1))
	q.openNotes()
}

func (a *askPrompt) reviewKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, askKeys.up):
		a.review.moveUp()
	case key.Matches(msg, askKeys.down):
		a.review.moveDown()
	case key.Matches(msg, askKeys.pick):
		if i := int(msg.String()[0] - '1'); i < a.review.count {
			a.review.cursor = i
		}
	case key.Matches(msg, askKeys.cancel):
		return a.interrupt()
	case key.Matches(msg, askKeys.choose):
		return a.submit()
	}
	return surfaceResult{}, nil
}

func (a *askPrompt) interrupt() (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true, intent: stopPromptOwnerMsg{session: rootSessionID}}, nil
}

func (a *askPrompt) paste(text string) (surfaceResult, tea.Cmd) {
	a.clearMouseSelection()
	if a.onReview() {
		return surfaceResult{}, nil
	}
	if row := a.questions[a.active].typedRow(); row != nil {
		return surfaceResult{}, row.update(tea.PasteMsg{Content: text})
	}
	return surfaceResult{}, nil
}

// mouse takes a wheel over the question, so the transcript behind it doesn't scroll.
func (a *askPrompt) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	if _, wheel := msg.(tea.MouseWheelMsg); wheel {
		return surfaceResult{}, nil, row >= 0
	}
	// The strip starts under the prompt's blank first row.
	if a.tabbed() && row >= 1 && row < 1+a.strip.rows {
		if click, ok := msg.(tea.MouseClickMsg); ok && click.Mouse().Button == tea.MouseLeft {
			if i, ok := a.strip.labelAt(row-1, click.Mouse().X); ok {
				a.active = i
			}
		}
		return surfaceResult{}, nil, true
	}
	if a.onReview() {
		return a.reviewMouse(msg, row)
	}
	q := a.questions[a.active]
	if q.ShowsPreviews() {
		return a.previewMouse(q, msg, row-a.titleRows())
	}
	i, onNotes, hit := q.rowAt(row-a.titleRows(), a.width)
	switch e := msg.(type) {
	case tea.MouseMotionMsg:
		// Keys on a typed row are text, so a drifting pointer never moves the cursor onto it or off it.
		if hit && !onNotes && q.typedRow() == nil && i != len(q.Options) {
			q.moveTo(i)
		}
	case tea.MouseClickMsg:
		if !hit || e.Mouse().Button != tea.MouseLeft {
			break
		}
		if onNotes {
			q.clickNotes()
			break
		}
		q.editingNotes = false
		q.moveTo(i)
		// A typed row sends on Enter only, so clicking into a half-written answer keeps it.
		if q.typedRow() == nil {
			res, cmd := a.choose()
			return res, cmd, true
		}
	}
	return surfaceResult{}, nil, true
}

// previewMouse moves the cursor with the pointer over the options, picks one on a click, and opens the notes on a click there.
func (a *askPrompt) previewMouse(q *askQuestion, msg tea.MouseMsg, y int) (surfaceResult, tea.Cmd, bool) {
	i, onNotes, hit := q.layout.at(y, msg.Mouse().X)
	switch e := msg.(type) {
	case tea.MouseMotionMsg:
		// While the notes are open the cursor stays on the option enter picks.
		if hit && !onNotes && !q.editingNotes {
			q.moveTo(i)
		}
	case tea.MouseClickMsg:
		if !hit || e.Mouse().Button != tea.MouseLeft {
			break
		}
		if onNotes {
			q.clickNotes()
			break
		}
		q.editingNotes = false
		q.moveTo(i)
		res, cmd := a.choose()
		return res, cmd, true
	}
	return surfaceResult{}, nil, true
}

func (q *askQuestion) moveTo(i int) {
	q.moved = q.moved || i != q.picker.cursor
	q.picker.cursor = i
}

func (a *askPrompt) reviewMouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	_, first := a.reviewBody(a.width)
	i := row - a.titleRows() - first
	if i < 0 || i >= a.review.count {
		return surfaceResult{}, nil, true
	}
	switch e := msg.(type) {
	case tea.MouseMotionMsg:
		a.review.cursor = i
	case tea.MouseClickMsg:
		if e.Mouse().Button == tea.MouseLeft {
			a.review.cursor = i
			res, cmd := a.submit()
			return res, cmd, true
		}
	}
	return surfaceResult{}, nil, true
}

func (a *askPrompt) choose() (surfaceResult, tea.Cmd) {
	q := a.questions[a.active]
	switch cursor := q.picker.cursor; {
	case cursor == q.chatRow():
		return a.send(true)
	case cursor == q.confirmRow():
		return a.next()
	case q.MultiSelect:
		q.selected[cursor] = !q.selected[cursor]
		return surfaceResult{}, nil
	}
	q.given = serverapi.AskQuestionAnswer{Picked: []string{q.Options[q.picker.cursor].Label}}
	return a.next()
}

// next moves past an answered question: a lone question sends at once, and several go on to the next page.
func (a *askPrompt) next() (surfaceResult, tea.Cmd) {
	if !a.tabbed() {
		return a.send(false)
	}
	a.active++
	return surfaceResult{}, nil
}

func (a *askPrompt) submit() (surfaceResult, tea.Cmd) {
	if a.review.cursor == askReviewCancel {
		return a.interrupt()
	}
	return a.send(false)
}

// send answers every question as it stands, or asks to chat about them with the answers so far.
func (a *askPrompt) send(chat bool) (surfaceResult, tea.Cmd) {
	answers := make([]serverapi.AskQuestionAnswer, len(a.questions))
	for i, q := range a.questions {
		answers[i] = q.reply()
		answers[i].Question = q.Question
	}
	answer := AskAnswer{Answers: answers, Chat: chat}
	if a.req.Response != nil {
		a.req.Response <- answer
	}
	return surfaceResult{close: true, intent: askAnsweredMsg{lines: askAnswerLines(answers, chat)}}, nil
}

// reply is the question's answer as it stands: a multi-select question's ticks and typed text, or what a single-select one was given, with its notes.
func (q *askQuestion) reply() serverapi.AskQuestionAnswer {
	if q.MultiSelect {
		return serverapi.AskQuestionAnswer{Picked: q.ticked(), Text: q.answer.value()}
	}
	reply := q.given
	if q.TakesNotes() {
		reply.Notes = q.notes.value()
	}
	return reply
}

func (q *askQuestion) ticked() []string {
	var labels []string
	for i, opt := range q.Options {
		if q.selected[i] {
			labels = append(labels, opt.Label)
		}
	}
	return labels
}

func (q *askQuestion) typedRow() *typedRow {
	switch {
	case q.editingNotes:
		return &q.notes
	case q.picker.cursor == len(q.Options) && !q.ShowsPreviews():
		return &q.answer
	}
	return nil
}

// rows counts the question's rows: its options, its own-answer row, a multi-select question's confirm row and the chat option, or one typed row alone.
func (q *askQuestion) rows() int {
	if len(q.Options) == 0 {
		return 1
	}
	return q.chatRow() + 1
}

// confirmRow is the row under a multi-select question's own answer that confirms its ticks, or -1 on a question without one.
func (q *askQuestion) confirmRow() int {
	if !q.MultiSelect || len(q.Options) == 0 {
		return -1
	}
	return len(q.Options) + 1
}

// chatRow follows the own-answer row, which a preview question doesn't have, and a multi-select question's confirm row.
func (q *askQuestion) chatRow() int {
	switch {
	case q.ShowsPreviews():
		return len(q.Options)
	case q.confirmRow() >= 0:
		return len(q.Options) + 2
	}
	return len(q.Options) + 1
}

// numberedRow is the row a digit names, since the confirm row has no number.
func (q *askQuestion) numberedRow(i int) int {
	if c := q.confirmRow(); c >= 0 && i >= c {
		return i + 1
	}
	return i
}

func (q *askQuestion) header() string {
	if q.shown.Header == "" {
		return "Question"
	}
	return q.shown.Header
}

const askHint = "↑/↓ move · enter select · esc interrupt"

func (q *askQuestion) hint() string {
	switch {
	case q.editingNotes:
		return "enter select · esc done"
	case q.TakesNotes():
		return "↑/↓ move · enter select · n add notes · esc interrupt"
	case len(q.Options) == 0:
		return "enter select · esc interrupt"
	}
	return askHint
}

func (a *askPrompt) view(width, maxHeight int) string {
	return a.selection.view(a.render(width, maxHeight), width, a.active)
}

func (a *askPrompt) render(width, maxHeight int) string {
	a.width = width
	if !a.tabbed() {
		q := a.questions[0]
		waiting := waitingLine(a.waiting)
		// The waiting line goes below the rows, so the mouse's row math never counts it.
		body := q.body(width, maxHeight-a.titleRows()-strings.Count(waiting, "\n")-2)
		return strings.TrimSuffix(panelView(q.header(), body+waiting+"\n", q.hint(), width), "\n")
	}
	strip := a.strip.draw("", a.pills(), a.active, width)
	hint := askHint
	if !a.onReview() {
		hint = a.questions[a.active].hint()
	}
	fixed := 1 + len(strip) + 2 + strings.Count(waitingLine(a.waiting), "\n")
	// Every page draws as tall as the tallest, so switching never moves the rows under the prompt, but never past the budget.
	pages := make([]string, 0, len(a.questions)+1)
	for _, q := range a.questions {
		pages = append(pages, q.body(width, maxHeight-fixed))
	}
	review, _ := a.reviewBody(width)
	pages = append(pages, review)
	tallest := 0
	for _, p := range pages {
		tallest = max(tallest, strings.Count(p, "\n"))
	}
	body := pages[a.active]
	body += strings.Repeat("\n", max(min(tallest, maxHeight-fixed)-strings.Count(body, "\n"), 0))
	return "\n" + strings.Join(strip, "\n") + "\n" + body + waitingLine(a.waiting) + "\n" + dimStyle.Render(hint)
}

// pills are the strip's labels: each question's header, boxed once it has an answer, then Submit.
func (a *askPrompt) pills() []string {
	pills := make([]string, 0, len(a.questions)+1)
	for i, q := range a.questions {
		box := "☐ "
		if q.reply().Answered() {
			box = "☒ "
		}
		label := q.shown.Header
		if label == "" {
			label = fmt.Sprintf("Q%d", i+1)
		}
		pills = append(pills, box+truncateLine(label, askPillWidth))
	}
	return append(pills, "✔ Submit")
}

// titleRows is what sits above a page's body: the blank first row and the header or the strip.
func (a *askPrompt) titleRows() int {
	if a.tabbed() {
		return 1 + a.strip.rows
	}
	return 1 + lipgloss.Height(wrapPanelText(a.questions[0].header(), a.width, 0))
}

// body is the question's page; height bounds only a preview question's box.
func (q *askQuestion) body(width, height int) string {
	if q.ShowsPreviews() {
		return q.previewBody(width, height)
	}
	cursor := q.picker.cursor
	var b strings.Builder
	b.WriteString("\n" + boldStyle.Render(wrapPanelText(q.shown.Question, width, 0)) + "\n\n")
	for i, opt := range q.shown.Options {
		b.WriteString(askOptionRow(i, cursor == i, opt.Label, opt.Description, q.MultiSelect, q.selected[i], width))
	}
	b.WriteString(q.answer.view(cursor == len(q.Options), width))
	if q.TakesNotes() {
		b.WriteString(q.listNotes(width))
	}
	if c := q.confirmRow(); c >= 0 {
		b.WriteString(q.confirmLine(cursor == c))
	}
	if len(q.Options) > 0 {
		b.WriteString(ruleLine(width) + "\n")
		b.WriteString(askOptionRow(len(q.Options)+1, cursor == q.chatRow(), askChatLabel, "", false, false, width))
	}
	return b.String()
}

// confirmLine is the confirm row: unnumbered, its label under the boxes above it.
func (q *askQuestion) confirmLine(focused bool) string {
	style := boldStyle
	if focused {
		style = selectedRowStyle.Bold(true)
	}
	pad := strings.Repeat(" ", len(fmt.Sprintf("%d. ", len(q.Options)+1)))
	return rowMarker(focused) + pad + style.Render(q.confirmLabel) + "\n"
}

// reviewBody is the review page and the line its choices start on.
func (a *askPrompt) reviewBody(width int) (string, int) {
	var b strings.Builder
	b.WriteString("\n" + boldStyle.Render("Review your answers") + "\n\n")
	answered := 0
	for _, q := range a.questions {
		if q.reply().Answered() {
			answered++
		}
	}
	if answered < len(a.questions) {
		b.WriteString(warnStyle.Render("⚠ You have not answered all questions") + "\n")
	}
	for _, q := range a.questions {
		if reply := q.reply(); reply.Answered() {
			b.WriteString("· " + wrapPanelText(q.shown.Question, width, 2) + "\n")
			b.WriteString("  → " + successStyle.Render(wrapPanelText(sanitizePanelText(shownAnswer(reply)), width, 4)) + "\n")
			if reply.Notes != "" {
				b.WriteString("    Notes: " + wrapPanelText(sanitizePanelText(reply.Notes), width, 11) + "\n")
			}
		}
	}
	b.WriteString("\n" + dimStyle.Render("Ready to submit your answers?") + "\n")
	first := strings.Count(b.String(), "\n")
	for i, choice := range askReviewChoices {
		b.WriteString(askOptionRow(i, a.review.cursor == i, choice, "", false, false, width))
	}
	return b.String(), first
}

// listNotes is the notes line under a single-select question's own answer, lined up with the rows' numbers.
func (q *askQuestion) listNotes(width int) string {
	var b strings.Builder
	for _, line := range q.notesLines(width - len(pickerNoPointer)) {
		b.WriteString(pickerNoPointer + line + "\n")
	}
	return b.String()
}

// rowAt finds the row at y, counted from the body's top, or reports the notes; it must mirror body's layout.
func (q *askQuestion) rowAt(y, width int) (row int, notes, hit bool) {
	// Above the options: a blank line, the question and a blank line after it.
	line := 2 + lipgloss.Height(wrapPanelText(q.shown.Question, width, 0))
	in := func(h int) bool { return y >= line && y < line+h }
	for i, opt := range q.shown.Options {
		h := askOptionHeight(opt.Label, opt.Description, width, askIndent(i, q.MultiSelect))
		if in(h) {
			return i, false, true
		}
		line += h
	}
	own := len(q.Options)
	h := q.answer.height(q.picker.cursor == own)
	if in(h) {
		return own, false, true
	}
	if own == 0 {
		return 0, false, false // a question with no options has no chat row
	}
	line += h
	if q.TakesNotes() {
		h := q.notes.height(q.editingNotes)
		if in(h) {
			return 0, true, true
		}
		line += h
	}
	if c := q.confirmRow(); c >= 0 {
		if in(1) {
			return c, false, true
		}
		line++
	}
	line++ // the rule before the chat option
	if in(askOptionHeight(askChatLabel, "", width, askIndent(own+1, false))) {
		return q.chatRow(), false, true
	}
	return 0, false, false
}

// shownQuestion is what the model wrote, stripped of what could move the cursor or redraw other rows.
func shownQuestion(q AskQuestion) AskQuestion {
	shown := AskQuestion{Question: sanitizePanelText(q.Question), Header: sanitizeLabel(q.Header)}
	for _, o := range q.Options {
		shown.Options = append(shown.Options, AskOption{
			Label:       sanitizeLabel(o.Label),
			Description: sanitizePanelText(o.Description),
			// sanitizePanelText makes a tab one space, which would flatten an indented snippet.
			Preview: sanitizePanelText(strings.ReplaceAll(o.Preview, "\t", "    ")),
		})
	}
	return shown
}

func newAskAnswerRow(q AskQuestion) typedRow {
	switch {
	case len(q.Options) == 0:
		return newTypedRow("", "Type your answer…")
	case q.MultiSelect:
		return newBoxedRow(fmt.Sprintf("%d. ", len(q.Options)+1), "Write my own answer…")
	}
	return newTypedRow(fmt.Sprintf("%d. ", len(q.Options)+1), "Write my own answer…")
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

func askOptionRow(i int, focused bool, label, desc string, multiSelect, checked bool, width int) string {
	num := fmt.Sprintf("%d. ", i+1)
	box := ""
	if multiSelect {
		box = askBox(checked)
	}
	indent := lipgloss.Width(pickerPointer) + len(num) + len(box)
	out := listRow(num+box+wrapPanelText(label, width, indent), focused) + "\n"
	if desc != "" {
		pad := strings.Repeat(" ", indent)
		out += dimStyle.Render(pad+wrapPanelText(desc, width, indent)) + "\n"
	}
	return out
}

func askBox(checked bool) string {
	if checked {
		return "[x] "
	}
	return "[ ] "
}

// askAnswerLines is what the transcript keeps of an answer: each question with its answer, or with chat for all of them.
func askAnswerLines(answers []serverapi.AskQuestionAnswer, chat bool) []askAnswerLine {
	lines := make([]askAnswerLine, len(answers))
	for i, a := range answers {
		lines[i] = askAnswerLine{question: a.Question, answer: shownAnswer(a), notes: a.Notes}
		if chat {
			lines[i].answer = askChatLabel
		}
	}
	return lines
}

// shownAnswer is an answer as the review and the answered block show it, notes aside.
func shownAnswer(a serverapi.AskQuestionAnswer) string {
	if !a.Chose() && a.Notes != "" {
		return askNotesOnly
	}
	return a.Joined()
}
