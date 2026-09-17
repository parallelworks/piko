package tui

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// transcriptItem is one renderable entry in the full-screen transcript. render
// returns display lines at the given content width. Items are stored as
// pointers so the model can mutate them in place (streaming text, tool results,
// collapse state) and re-render.
type transcriptItem interface {
	render(width int) []string
}

const (
	// What a collapsed tool block shows of its body and of its header, before
	// the "+N more" note.
	fsToolBodyLines = 12
	fsToolArgLines  = 10
	// toolArgIndent hangs wrapped argument rows under the tool name, which also
	// keeps model-authored text out of column 0 where it could forge a "●" row.
	toolArgIndent = 4
)

type bannerItem struct{ text string }

func (b *bannerItem) render(int) []string {
	return strings.Split(b.text, "\n")
}

type noticeItem struct {
	text  string
	style lipgloss.Style
	local bool // written by the UI, not derived from the conversation history
	// detail is a longer body behind the line, such as the report a child
	// delivered, shown only when the notice is opened. A notice starts closed
	// whatever the transcript-wide default: the report is the child's, and the
	// line is what the main conversation has to say about it.
	detail string
	opened bool
}

const noticeDetailIndent = 4

func (n *noticeItem) setCollapsed(v bool)  { n.opened = !v }
func (n *noticeItem) isCollapsed() bool    { return !n.opened }
func (n *noticeItem) canCollapse(int) bool { return n.detail != "" }

func (n *noticeItem) render(width int) []string {
	out := styledLines(n.style, "", ansi.Wrap(n.text, max(width, 1), ""))
	if n.detail == "" || !n.opened {
		return out
	}
	indent := strings.Repeat(" ", noticeDetailIndent)
	return append(out, styledLines(dimStyle, indent, ansi.Wrap(n.detail, max(width-noticeDetailIndent, 1), ""))...)
}

// styledLines renders each line of text separately: a transcript item must
// return one entry per display line or repaintItem's line accounting drifts.
func styledLines(style lipgloss.Style, indent, text string) []string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = indent + style.Render(line)
	}
	return lines
}

const compactProgressCells = 24

// compactItem is the in-transcript progress block for a running /compact. Its
// bar is indeterminate: compaction is one model round trip with no completion
// fraction to report, so a sweeping window stands in for a percentage.
type compactItem struct {
	start        time.Time
	elapsed      time.Duration // frozen once the run ends
	phase        int
	spinnerFrame string
	done         bool
	cancelled    bool
	err          error
}

// age is the live duration while the run is going and the frozen one after.
func (c *compactItem) age() time.Duration {
	if c.elapsed > 0 {
		return c.elapsed
	}
	return time.Since(c.start).Truncate(time.Second)
}

func (c *compactItem) finish(err error) {
	c.elapsed = c.age()
	c.done, c.err = true, err
}

func (c *compactItem) cancel() {
	c.elapsed = c.age()
	c.done, c.cancelled = true, true
}

func (c *compactItem) glyph() string {
	if c.spinnerFrame != "" {
		return c.spinnerFrame
	}
	return toolDotStyle.Render("●") + " "
}

// progressTrack renders the sweeping window. An empty spinner frame means
// reduce-motion is on, so the window parks at the start instead of moving.
func (c *compactItem) progressTrack() string {
	const window = 4
	cells := make([]rune, compactProgressCells)
	for i := range cells {
		cells[i] = '▱'
	}
	head := 0
	if c.spinnerFrame != "" {
		// The window leads by its own width so it sweeps off the end, but the
		// cycle stops one short of that: a full window past the last cell would
		// render a frame with nothing lit, reading as a dead bar.
		head = c.phase % (compactProgressCells + window - 1)
	}
	for i := range window {
		if cell := head - i; cell >= 0 && cell < compactProgressCells {
			cells[cell] = '▰'
		}
	}
	return string(cells)
}

func (c *compactItem) render(int) []string {
	switch {
	case c.cancelled:
		return styledLines(dimStyle, "  ", fmt.Sprintf("Compaction cancelled after %s", c.elapsed))
	case c.err != nil:
		return styledLines(errorStyle, "  ", "Compaction failed: "+c.err.Error())
	case c.done:
		return styledLines(toolResultStyle, "  ", fmt.Sprintf("Compacted the conversation in %s", c.elapsed))
	}
	header := "  " + c.glyph() + activityStyle.Render("Compacting conversation…")
	meta := fmt.Sprintf("%s · esc to interrupt", c.age())
	return []string{header, "    " + toolGutterStyle.Render(c.progressTrack()) + " " + dimStyle.Render(meta)}
}

// stickyHeaderer is a transcript item that can pin a one-line summary of itself
// to the top of the viewport once it scrolls out of view.
type stickyHeaderer interface {
	stickyLine(width int) string
}

type userItem struct {
	text     string
	who      string // the author's username; "you" when unknown
	fromMain bool   // sent by the main session's model, not typed by the user
}

func (u *userItem) render(width int) []string {
	header := u.who
	if u.fromMain {
		header = "main"
	} else if header == "" {
		header = "you"
	}
	return append([]string{userPrefixStyle.Render(header)}, messageBandLines(u.text, width, "")...)
}

// A command name reads as one when it opens a word; the trailing slash keeps
// paths like /usr/local out.
var slashCommandPattern = regexp.MustCompile(`(^|[\s(\[])/[A-Za-z][A-Za-z0-9_:.-]*/?`)

// highlightSlashCommands colors every /command in a message. A command can sit
// mid-sentence, so only its own token is styled, not the words around it.
func highlightSlashCommands(text string) string {
	return slashCommandPattern.ReplaceAllStringFunc(text, func(match string) string {
		if strings.HasSuffix(match, "/") {
			return match
		}
		slash := strings.Index(match, "/")
		return match[:slash] + slashCmdStyle.Render(match[slash:])
	})
}

// messageBandLines wraps a message behind a "> " prefix on a full-width band.
// The indent sits outside the band.
func messageBandLines(text string, width int, indent string) []string {
	text = highlightSlashCommands(text)
	w := max(width-ansi.StringWidth(indent), 4)
	style := userBandStyle()
	band := func(s string) string {
		if pad := w - ansi.StringWidth(s); pad > 0 {
			s += strings.Repeat(" ", pad)
		}
		return indent + style.Render(s)
	}
	var out []string
	prefix := "> "
	for line := range strings.SplitSeq(text, "\n") {
		for wrapped := range strings.SplitSeq(ansi.Wrap(line, w-2, ""), "\n") {
			out = append(out, band(prefix+wrapped))
			prefix = "  "
		}
	}
	return out
}

// stickyLine ellipsizes when the message continues past the line it can pin.
func (u *userItem) stickyLine(width int) string {
	head, rest, _ := strings.Cut(u.text, "\n")
	if strings.TrimSpace(rest) != "" {
		head += "…"
	}
	w := max(width, 4)
	s := ansi.Truncate("> "+highlightSlashCommands(head), w, "…")
	if pad := w - ansi.StringWidth(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return userBandStyle().Render(s)
}

// askAnswerItem renders an answered AskUserQuestion, standing in for the suppressed raw tool call.
type askAnswerItem struct {
	question string
	answer   string
}

func (a *askAnswerItem) render(int) []string {
	header := "  " + toolDotStyle.Render("●") + " " + toolNameStyle.Render("User answered the question:")
	q := clip(strings.ReplaceAll(a.question, "\n", " "), 100)
	line := resultGutter() + toolResultStyle.Render("· "+q+" → "+a.answer)
	return []string{header, line}
}

// commandAnswerIndent is what commandAnswerItem's gutter costs, so a caller can
// fit its text to the columns that remain.
const commandAnswerIndent = 6

// commandAnswerItem is a slash command's answer, gutter-marked under the
// invocation that asked for it the way a tool result attaches to its header —
// without it an answer lands in the transcript with nothing tying it to the
// command that produced it. /plan and /goal both file one.
type commandAnswerItem struct {
	text  string
	style lipgloss.Style
}

func (c *commandAnswerItem) attachesUp() bool { return true }

func (c *commandAnswerItem) render(width int) []string {
	body := ansi.Wrap(c.text, max(width-commandAnswerIndent, 4), "")
	var out []string
	for i, line := range strings.Split(body, "\n") {
		prefix := strings.Repeat(" ", commandAnswerIndent)
		if i == 0 {
			prefix = resultGutter()
		}
		out = append(out, prefix+c.style.Render(line))
	}
	return out
}

// planItem renders a plan the user has decided on. The body is markdown the
// model wrote, boxed rather than gutter-marked like a tool result: a plan is a
// document, and the border is what makes it read as one.
type planItem struct {
	plan string
	// lines is the last render, kept because RenderMarkdown's memo is keyed by
	// one width: a plan asking for its inner width flushes what the assistant
	// items rendered at the outer one, and re-rendering both on every rebuild is
	// the cost. Invalidated by width, and by replacePlanItem on a ctrl+g edit.
	lines []string
	width int
}

func (p *planItem) render(width int) []string {
	if p.lines != nil && p.width == width {
		return p.lines
	}
	// Two border columns plus a padding column each side; the box must stay
	// inside lineW, which truncates every transcript line.
	body := RenderMarkdown(p.plan, max(width-4, 20))
	boxed := planBoxStyle.Width(max(width, 20)).Render(strings.TrimRight(body, "\n"))
	p.lines, p.width = strings.Split(boxed, "\n"), width
	return p.lines
}

// shellEchoItem is the `! command` line echoed when a shell shortcut runs.
type shellEchoItem struct{ command string }

func (b *shellEchoItem) render(int) []string {
	return []string{shellPrefixStyle.Render("!") + " " + b.command}
}

// shellOutputItem holds a shell shortcut's output. Lines render raw so ANSI the
// command emitted (e.g. colored git output) survives reflow.
type shellOutputItem struct{ output string }

func (b *shellOutputItem) render(int) []string {
	return strings.Split(b.output, "\n")
}

// assistantItem accumulates streamed markdown source in raw and caches the
// glamour render in rendered; the model refreshes rendered as text streams in.
type assistantItem struct {
	model     string
	raw       string
	rendered  string
	streaming bool
}

func (a *assistantItem) render(int) []string {
	body := a.rendered
	if body == "" {
		body = a.raw
	}
	out := []string{aiPrefixStyle.Render(a.model)}
	return append(out, strings.Split(body, "\n")...)
}

type thinkingItem struct {
	raw       string
	rendered  string
	streaming bool
	started   time.Time
	duration  time.Duration
	collapsed bool
}

const thinkingIndent = 4

func (t *thinkingItem) setCollapsed(v bool)  { t.collapsed = v }
func (t *thinkingItem) isCollapsed() bool    { return t.collapsed }
func (t *thinkingItem) canCollapse(int) bool { return !t.streaming }

func (t *thinkingItem) render(width int) []string {
	if t.streaming {
		return t.body(width)
	}
	out := []string{"  " + thinkingStyle.Render("∴ "+t.label())}
	if t.collapsed {
		return out
	}
	return append(out, t.body(width)...)
}

func (t *thinkingItem) body(width int) []string {
	indent := strings.Repeat(" ", thinkingIndent)
	if t.rendered != "" {
		lines := strings.Split(t.rendered, "\n")
		for i, line := range lines {
			lines[i] = indent + line
		}
		return lines
	}
	raw := strings.TrimSpace(t.raw)
	if raw == "" {
		return nil
	}
	return styledLines(thinkingStyle, indent, ansi.Wrap(raw, max(width-thinkingIndent, 1), ""))
}

func (t *thinkingItem) label() string {
	if h := thinkingHeading(t.raw); h != "" {
		return h
	}
	if t.duration > 0 {
		return "Thought for " + formatThinkingDuration(t.duration)
	}
	return "Thinking"
}

// thinkingHeading is the first line when the model wrote it as a heading
// ("# Title" or "**Title**"), the way reasoning summaries open, so the folded
// line says what the thought was about. Prose gets no label of its own.
func thinkingHeading(raw string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(raw), "\n")
	line = strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(line, "#"):
		line = strings.TrimSpace(strings.TrimLeft(line, "#"))
	case len(line) > 4 && strings.HasPrefix(line, "**") && strings.HasSuffix(line, "**"):
		line = strings.TrimSpace(line[2 : len(line)-2])
	default:
		return ""
	}
	return clip(sanitizeLabel(line), 60)
}

// appendThinking adds a finished thought, merging it into one directly above
// it: two thoughts with nothing visible between them (a hidden TodoWrite, say)
// read as one, not as a stack of identical lines.
func appendThinking(items []transcriptItem, th *thinkingItem, width int) []transcriptItem {
	if n := len(items); n > 0 {
		if prev, ok := items[n-1].(*thinkingItem); ok && !prev.streaming {
			prev.raw += "\n\n" + th.raw
			prev.duration += th.duration
			renderThinking(prev, width)
			return items
		}
	}
	renderThinking(th, width)
	return append(items, th)
}

func formatThinkingDuration(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Second {
		return "<1s"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
}

// turnHeaderItem opens the assistant's section of a turn whose first visible
// action is a tool call, so tool blocks never read as part of the user's
// message above them.
type turnHeaderItem struct{ model string }

func (h *turnHeaderItem) render(int) []string { return []string{aiPrefixStyle.Render(h.model)} }

// collapsibleBlock is a transcript item whose body can be expanded or collapsed
// (tool output, subagent activity, a rollup of consecutive tool calls). The
// collapsed flag is derived state: collapseChoices.applyTo is its only writer.
type collapsibleBlock interface {
	setCollapsed(bool)
	isCollapsed() bool
	canCollapse(width int) bool
}

// attachedBlock is a transcript item that reads as a continuation of the one
// above it, so renderItemLines drops the blank line it puts between blocks —
// between a command and its own answer that gap reads as a missing reply.
type attachedBlock interface{ attachesUp() bool }

// attachesUp reports whether an item wants no separator above it.
func attachesUp(it transcriptItem) bool {
	a, ok := it.(attachedBlock)
	return ok && a.attachesUp()
}

// subagentLaunchItem announces the background children spawned back-to-back in
// one turn as a single grouped notice: a count line with the switcher hint and
// one bold description row per child. Completions arrive later as their own
// lines, so the group only ever grows.
type subagentLaunchItem struct {
	rows []subagentLaunchRow
}

type subagentLaunchRow struct {
	description string
	color       string
}

func (s *subagentLaunchItem) render(width int) []string {
	noun := "agents"
	if len(s.rows) == 1 {
		noun = "agent"
	}
	out := []string{"  " + toolDotStyle.Render("●") + " " + boldStyle.Render(strconv.Itoa(len(s.rows))) +
		" background " + noun + " launched " + dimStyle.Render("(↓ to manage)")}
	for i, r := range s.rows {
		branch := "├"
		if i == len(s.rows)-1 {
			branch = "└"
		}
		desc := clip(r.description, max(width-6, 20))
		name := boldStyle.Render(desc)
		if st, ok := agentColorStyle(r.color); ok {
			name = st.Bold(true).Render(desc)
		}
		out = append(out, "    "+toolGutterStyle.Render(branch)+" "+name)
	}
	return out
}

// subagentItem renders a delegated Task as a nested block. Collapsed (default)
// it shows a spinner + latest action while running, or a completion summary once
// finished. Expanded (ctrl+o / click) it shows the full live activity feed so
// the user can watch what the subagent is doing step by step.
type subagentItem struct {
	description  string
	agentType    string // custom agent type; the block title when set
	actions      []string
	latestAction string
	summary      string
	spinnerFrame string
	done         bool
	isError      bool
	collapsed    bool
	background   bool   // survives a root-turn interrupt
	color        string // agent-type display color for the task dot
}

func (s *subagentItem) setCollapsed(v bool)  { s.collapsed = v }
func (s *subagentItem) isCollapsed() bool    { return s.collapsed }
func (s *subagentItem) canCollapse(int) bool { return len(s.actions) > 0 }

func (s *subagentItem) doneStyle() lipgloss.Style {
	if s.isError {
		return errorStyle
	}
	return toolResultStyle
}

func (s *subagentItem) completionLabel() string {
	if s.isError {
		return "Failed"
	}
	return "Done"
}

func (s *subagentItem) spinner() string {
	if s.spinnerFrame != "" {
		return s.spinnerFrame
	}
	return toolDotStyle.Render("●")
}

func (s *subagentItem) render(width int) []string {
	dot := toolDotStyle.Render("●")
	if st, ok := agentColorStyle(s.color); ok {
		dot = st.Render("●")
	}
	title := "Task"
	if s.agentType != "" {
		title = s.agentType
	}
	// The description is model-controlled; clip it so a long one ends in an
	// ellipsis instead of being cut off at the terminal edge.
	desc := clip(s.description, max(width-lipgloss.Width(title)-6, 20))
	header := "  " + dot + " " + toolNameStyle.Render(title) + toolArgsStyle.Render("("+desc+")")
	gutter := "    " + toolGutterStyle.Render("⎿") + " "

	if !s.collapsed {
		out := []string{header}
		prefixAt := func(i int) string {
			if i == 0 {
				return gutter
			}
			return diffIndent
		}
		for i, a := range s.actions {
			marker := ""
			if !s.done && i == len(s.actions)-1 {
				marker = s.spinner() + " "
			}
			out = append(out, prefixAt(i)+marker+toolResultStyle.Render(a))
		}
		if s.done {
			out = append(out, prefixAt(len(s.actions))+s.doneStyle().Render(s.completionLabel()+" ("+s.summary+")"))
		} else if len(s.actions) == 0 {
			out = append(out, gutter+s.spinner()+" "+toolResultStyle.Render("working"))
		}
		return out
	}

	if s.done {
		return []string{header, gutter + s.doneStyle().Render(s.completionLabel()+" ("+s.summary+")")}
	}
	action := s.latestAction
	if action == "" {
		action = "working"
	}
	hint := ""
	if len(s.actions) > 0 {
		hint = dimStyle.Render("  (ctrl+o to expand)")
	}
	return []string{header, gutter + s.spinner() + " " + toolResultStyle.Render(action) + hint}
}

// toolItem renders a Claude Code-style tool block: `● Name(args)` header, an
// optional +/- diff, and a `⎿ result` gutter line once the tool finishes.
type toolItem struct {
	name   string
	args   string
	result string
	// isError is set once the call finishes, from the harness flag and from the
	// result text — Bash, WebFetch and GrepSearch report failure in-band with a
	// nil error, and replayed history has no flag at all.
	isError   bool
	done      bool
	collapsed bool
	// hookModified marks args rewritten by a PreToolUse hook, so the displayed
	// call is visibly not what the model originally sent.
	hookModified bool
	// planFile marks a write to the harness's own plan file, whose diff the plan
	// block below it repeats in full.
	planFile bool
	// startLine is the 1-based file line the diff begins at (0 = unknown → no gutter).
	startLine int
	// rows is argRows' last answer, valid for the width and the args it wrapped.
	rows      []string
	rowsWidth int
	rowsArgs  string
}

func (t *toolItem) setCollapsed(v bool)        { t.collapsed = v }
func (t *toolItem) isCollapsed() bool          { return t.collapsed }
func (t *toolItem) canCollapse(width int) bool { return t.collapsible(width) }

func (t *toolItem) render(width int) []string {
	// An edit renders its whole diff, collapsed or not: ctrl+o is a transcript-wide
	// mode, so hiding the change behind it expands everything else too. The plan
	// file is the exception, and stays folded until asked for: during review the
	// plan block below prints the same content, and during implementation the
	// user is reading code changes, not the agent's plan bookkeeping.
	var diff []string
	edited := false
	if d := renderEditDiff(t.name, t.args, width, t.startLine); d != "" {
		edited = true
		if !t.planFile || !t.collapsed {
			diff = strings.Split(d, "\n")
		}
	}

	out := t.headerLines(width)
	if t.hookModified {
		out[len(out)-1] += dimStyle.Render(" (args rewritten by hook)")
	}
	if t.done && edited {
		out = append(out, resultGutter()+t.editOutcome())
	}
	out = append(out, diff...)
	if t.done && !edited {
		// A tool kept out of rollups is kept out because its body is the point,
		// and a failure's body is the point too. Everything else collapses to its
		// summary and shows full output only under ctrl+o.
		switch {
		case t.collapsed && groupableTool(t.name) && !t.isError:
			out = append(out, resultGutter()+t.resultStyle().Render(t.summary()))
		default:
			out = append(out, t.resultBody()...)
		}
	}
	return out
}

func toolTitle(name string) string {
	return "  " + toolDotStyle.Render("●") + " " + toolNameStyle.Render(toolHeaderFor(name).Label)
}

// headerLines renders "● Name(args)" over as many rows as the arguments need,
// capped at fsToolArgLines while the block is collapsed.
func (t *toolItem) headerLines(width int) []string {
	title := toolTitle(t.name)
	rows := t.argRows(width)
	if len(rows) == 0 {
		return []string{title}
	}

	more := 0
	if t.collapsed && len(rows) > fsToolArgLines {
		more = len(rows) - fsToolArgLines
		rows = rows[:fsToolArgLines]
	}

	pad := strings.Repeat(" ", toolArgIndent)
	out := make([]string, 0, len(rows)+1)
	for i, r := range rows {
		if i == 0 {
			r = "(" + r
		}
		if more == 0 && i == len(rows)-1 {
			r += ")"
		}
		if i == 0 {
			out = append(out, title+toolArgsStyle.Render(r))
			continue
		}
		out = append(out, pad+toolArgsStyle.Render(r))
	}
	if more > 0 {
		out = append(out, moreLinesNote(pad, more, " (ctrl+o)"))
	}
	return out
}

// argRows wraps the arguments to the transcript width. The first row starts
// after "● Name(", so it gets a narrower budget than the rows hanging below it.
// The rows are kept: every frame renders them and every click asks whether they
// are capped, and wrapping an argument the size of a heredoc is not free.
func (t *toolItem) argRows(width int) []string {
	if t.rows != nil && t.rowsWidth == width && t.rowsArgs == t.args {
		return t.rows
	}
	out := []string{}
	if args := fullToolArgs(toolHeaderFor(t.name).Arg, t.args); args != "" {
		first := max(width-lipgloss.Width(toolTitle(t.name))-1, 1)
		rest := max(width-toolArgIndent, 1)
		for hard := range strings.SplitSeq(args, "\n") {
			budget := rest
			if len(out) == 0 {
				budget = first
			}
			out = append(out, strings.Split(ansi.Wrap(hard, budget, ""), "\n")...)
		}
		closeRowLinks(out)
	}
	t.rows, t.rowsWidth, t.rowsArgs = out, width, t.args
	return out
}

func (t *toolItem) headerCapped(width int) bool {
	return len(t.argRows(width)) > fsToolArgLines
}

func (t *toolItem) summary() string { return toolSummary(t.name, t.args, t.result, t.isError) }

// editOutcome is the row above an edit's diff, returned already rendered rather
// than wrapped in the dim result style, which would bleed through the gaps
// between its bold runs. A failure keeps the dim (or red) styling.
func (t *toolItem) editOutcome() string {
	if !t.isError && !resultFailed(t.name, t.result) {
		if s := editSummary(t.name, t.args, boldText); s != "" {
			return s
		}
	}
	return t.resultStyle().Render(summarizeToolResult(t.result))
}

// blockRef identifies a collapsible block by tool-call ordinal — a call's index
// in conversation order, counting a rollup's members individually. run marks the
// rollup starting at that ordinal rather than the call itself. Grouping changes
// the block layout but not the call order, so a ref outlives a rebuild that
// folds a call into a run.
type blockRef struct {
	ordinal int
	run     bool
}

// collapseChoices records the blocks a session's user has explicitly opened or
// closed. It is the session's state, not the items': a block's collapsed field
// is derived from it by applyTo and written nowhere else, so rebuilding the
// transcript from history cannot lose a choice. An absent ref means the block
// still follows the transcript-wide default.
type collapseChoices struct {
	calls map[int]bool
	runs  map[int]bool
}

func (c *collapseChoices) set(ref blockRef, collapsed bool) {
	m := &c.calls
	if ref.run {
		m = &c.runs
	}
	if *m == nil {
		*m = make(map[int]bool)
	}
	(*m)[ref.ordinal] = collapsed
}

// clear drops every choice, so the transcript-wide default governs again.
func (c *collapseChoices) clear() { c.calls, c.runs = nil, nil }

// applyTo derives each block's collapsed flag from the choices, falling back to
// the default. It is the only writer of that flag.
func (c collapseChoices) applyTo(items []transcriptItem, collapsed bool) {
	n := 0
	for _, it := range items {
		switch v := it.(type) {
		case *toolGroupItem:
			v.collapsed = choiceOr(c.runs, n, collapsed)
			for _, t := range v.tools {
				t.collapsed = choiceOr(c.calls, n, collapsed)
				n++
			}
			for _, mem := range v.members {
				if th, ok := mem.(*thinkingItem); ok {
					th.collapsed = collapsed
				}
			}
		case collapsibleBlock:
			v.setCollapsed(choiceOr(c.calls, n, collapsed))
			n++
		}
	}
}

func choiceOr(m map[int]bool, ordinal int, fallback bool) bool {
	if v, ok := m[ordinal]; ok {
		return v
	}
	return fallback
}

// callsBefore counts the tool calls preceding an item, giving it its ordinal.
func callsBefore(items []transcriptItem, idx int) int {
	n := 0
	for _, it := range items[:idx] {
		switch v := it.(type) {
		case *toolGroupItem:
			n += len(v.tools)
		case collapsibleBlock:
			n++
		}
	}
	return n
}

// groupableTool reports whether a call may be folded into a rollup. Edits are
// excluded because their body is the point; Task because a viewed child emits
// its starts and ends in batches a run would swallow. TodoWrite never gets here
// (it is hidden from the transcript) but stays listed so that reversing the
// hiding cannot silently fold plans into a run.
func groupableTool(name string) bool {
	switch name {
	case "EditFile", "WriteFile", "TodoWrite", "Task":
		return false
	}
	return true
}

// appendToolBlock extends the run of consecutive calls above it. A lone call
// keeps its own block, so the second groupable call promotes the pair; anything
// else appended in between ends the run, except thinking: a thought between
// two calls folds into the run with the work it preceded, and shows again when
// the run is opened. Live and replayed transcripts both route through here so
// the two cannot drift.
func appendToolBlock(items []transcriptItem, t *toolItem) []transcriptItem {
	if !groupableTool(t.name) {
		return append(items, t)
	}
	k := len(items)
	for k > 0 {
		if _, ok := items[k-1].(*thinkingItem); !ok {
			break
		}
		k--
	}
	if k == 0 {
		return append(items, t)
	}
	between := items[k:]
	switch prev := items[k-1].(type) {
	case *toolGroupItem:
		prev.members = append(prev.members, between...)
		prev.add(t)
		return items[:k]
	case *toolItem:
		if groupableTool(prev.name) {
			g := &toolGroupItem{}
			g.add(prev)
			g.members = append(g.members, between...)
			g.add(t)
			return append(items[:k-1], g)
		}
	}
	return append(items, t)
}

// toolGroupItem rolls a run of consecutive tool calls into one line —
// "Read 6 files, searched for 7 patterns" — the way Claude Code does. It owns
// its members' layout rather than being a span of items because lineOwner maps
// each content row to a single transcript index.
type toolGroupItem struct {
	tools []*toolItem
	// members is the run in order, the calls plus the thoughts folded between
	// them; tools is the calls alone, which is what ordinals and the rollup
	// sentence count.
	members      []transcriptItem
	collapsed    bool
	spinnerFrame string
	// shown and owners map each rendered row back to the member that drew it,
	// refreshed by render, so a click resolves to one call rather than the run.
	// An owner of -1 is the rollup line, a separator, or a folded thought.
	shown  []transcriptItem
	owners []int
}

func (g *toolGroupItem) add(t *toolItem) {
	g.tools = append(g.tools, t)
	g.members = append(g.members, t)
}

// allMembers tolerates a run built from its calls alone.
func (g *toolGroupItem) allMembers() []transcriptItem {
	if len(g.members) > 0 {
		return g.members
	}
	out := make([]transcriptItem, len(g.tools))
	for i, t := range g.tools {
		out[i] = t
	}
	return out
}

func (g *toolGroupItem) setCollapsed(v bool)  { g.collapsed = v }
func (g *toolGroupItem) isCollapsed() bool    { return g.collapsed }
func (g *toolGroupItem) canCollapse(int) bool { return len(g.tools) > 0 }

// visibleMembers are the calls that render as their own block. Collapsed, that
// is the calls still in flight — a run summarizes what it already did, but what
// it is doing right now has to be readable in full, or a shell command scrolls
// past having never shown what it ran. A finished member the user opened is no
// exception, or closing a run leaves the call you opened stranded under it. The
// choice is kept, so reopening the run brings the call back expanded.
func (g *toolGroupItem) visibleMembers() []transcriptItem {
	if !g.collapsed {
		return g.allMembers()
	}
	var live []transcriptItem
	for _, t := range g.tools {
		if !t.done {
			live = append(live, t)
		}
	}
	return live
}

func (g *toolGroupItem) active() bool {
	for _, t := range g.tools {
		if !t.done {
			return true
		}
	}
	return false
}

func (g *toolGroupItem) failed() bool {
	for _, t := range g.tools {
		if t.isError {
			return true
		}
	}
	return false
}

func (g *toolGroupItem) marker() string {
	if g.spinnerFrame != "" {
		return g.spinnerFrame
	}
	return toolDotStyle.Render("●")
}

func (g *toolGroupItem) render(width int) []string {
	g.shown = g.visibleMembers()

	names := make([]string, 0, len(g.tools))
	for _, t := range g.tools {
		names = append(names, t.name)
	}
	active := g.active()

	var out []string
	g.owners = nil
	// The rollup line is drawn in both states: collapsed it stands in for the
	// run, expanded it heads it — and either way it is the row a click toggles,
	// so an expanded run can always be closed again.
	if s := rollupSentence(names, active); s != "" {
		lead, style := "  ", toolResultStyle
		if active {
			// A failure has no block of its own to be red, so while the run is
			// working its line carries the color instead.
			lead = g.marker() + " "
			if g.failed() {
				style = errorStyle
			}
		}
		out = append(out, lead+style.Render(s))
		g.owners = append(g.owners, -1)
	}

	// renderItemLines gives the members the same blank-separator layout they had
	// as top-level items, so an expanded run is indistinguishable from the
	// ungrouped blocks it replaced.
	body, owners := renderItemLines(g.shown, width)
	out = append(out, body...)
	g.owners = append(g.owners, owners...)

	if len(out) == 0 {
		// Nothing to say yet: hold a row so the separators around the item keep
		// bracketing something and the line accounting stays honest.
		out = append(out, "  "+dimStyle.Render("(no tool calls)"))
		g.owners = append(g.owners, -1)
	}

	// An opened run sits on a band so its extent is obvious: everything shaded
	// belongs to the run, and clicking the shading (rather than a call inside
	// it) closes the run back to its one line.
	if !g.collapsed {
		bg := bandSGR()
		for i, l := range out {
			out[i] = paintBackground(l, bg, max(width, 1))
		}
	}
	return out
}

// memberAt resolves a row inside the run to the member that drew it; the rollup
// line and the separators belong to the run itself and report -1.
func (g *toolGroupItem) memberAt(offset int) int {
	if offset < 0 || offset >= len(g.owners) {
		return -1
	}
	if o := g.owners[offset]; o >= 0 && o < len(g.shown) {
		if t, ok := g.shown[o].(*toolItem); ok {
			return slices.Index(g.tools, t)
		}
	}
	return -1
}

func (t *toolItem) resultStyle() lipgloss.Style {
	if t.isError {
		return errorStyle
	}
	return toolResultStyle
}

// resultGutter is the ⎿ lead-in every answer that hangs off the block above it
// shares — a tool's result, and a /plan answer under its invocation.
func resultGutter() string {
	return "    " + toolGutterStyle.Render("⎿") + " "
}

// resultBody renders a tool's recorded output under the ⎿ gutter, aligning
// continuation lines and capping a collapsed body at fsToolBodyLines. It is the
// form for the blocks summary() cannot speak for: a failure, and a tool kept out
// of rollups because its body is the point.
func (t *toolItem) resultBody() []string {
	style := t.resultStyle()
	result := strings.TrimRight(t.result, "\n")
	if strings.TrimSpace(result) == "" {
		return []string{resultGutter() + style.Render("(no output)")}
	}

	lines := strings.Split(result, "\n")
	more := 0
	if t.collapsed && len(lines) > fsToolBodyLines {
		more = len(lines) - fsToolBodyLines
		lines = lines[:fsToolBodyLines]
	}

	out := make([]string, 0, len(lines)+1)
	for i, l := range lines {
		prefix := diffIndent
		if i == 0 {
			prefix = resultGutter()
		}
		out = append(out, prefix+style.Render(l))
	}
	if more > 0 {
		out = append(out, moreLinesNote(diffIndent, more, " (ctrl+o)"))
	}
	return out
}

// collapsible reports whether the block has a body worth a toggle, gating no-op clicks.
func (t *toolItem) collapsible(width int) bool {
	// Reading the command is reason enough to expand a call that has not
	// finished, so a capped header answers before the result gates below.
	if t.headerCapped(width) {
		return true
	}
	// An edit already shows its whole diff, so a toggle would reveal nothing —
	// except a plan save, which is the one edit that renders folded. Answered by
	// name because this is on the click path, where rendering one to check costs ~600ms.
	if editDiffTool(t.name) {
		return t.planFile
	}
	if !t.done || strings.TrimSpace(t.result) == "" {
		return false
	}
	if groupableTool(t.name) && !t.isError {
		// Collapsing folds the whole body to one summary line, so any body at all
		// renders differently.
		return true
	}
	return len(strings.Split(strings.TrimRight(t.result, "\n"), "\n")) > fsToolBodyLines
}
