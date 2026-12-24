package tui

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
)

// transcriptItem is held by pointer, so streaming text, results and collapse mutate it in place.
type transcriptItem interface {
	render(width int) []string
}

const (
	// A collapsed tool block's body and header caps, before the "+N more" note.
	fsToolBodyLines = 12
	fsToolArgLines  = 10
	// stepIndent is where a step's text starts, after its dot; it keeps model text out of column 0, where it could forge a "●" row.
	stepIndent = 2
)

type bannerItem struct {
	banner Banner
	// announcement is the startup announcement under the header; unlike the header's own lines, it can be long enough to wrap.
	announcement string
}

func (b *bannerItem) render(width int) []string {
	lines := strings.Split(b.banner.render(), "\n")
	if b.announcement == "" {
		return lines
	}
	lines = append(lines, "")
	bar := accentStyle.Render("▎") + " "
	for line := range strings.SplitSeq(ansi.Wrap(b.announcement, max(width-ansi.StringWidth(bar), 1), ""), "\n") {
		lines = append(lines, bar+line)
	}
	return lines
}

type noticeItem struct {
	mark  string // such as compaction's ✻, which sits in the step dots' column ahead of the text
	text  string
	style lipgloss.Style
	local bool // written by the UI, not derived from the conversation history
	// detail, such as an automatic compaction's summary, shows only while the notice is opened.
	detail string
	opened bool
}

const noticeDetailIndent = 4

func noticeStyle(warn bool) lipgloss.Style {
	if warn {
		return warnStyle
	}
	return dimStyle
}

// newNotice draws a notice alike live and from history, so a reseed leaves it as it was.
func newNotice(text string, warn bool) *noticeItem {
	n := &noticeItem{text: strings.TrimSpace(text), style: noticeStyle(warn)}
	if rest, ok := strings.CutPrefix(n.text, compactedMark+" "); ok {
		n.mark, n.text = compactedMark, rest
	}
	return n
}

// scheduledRunMark leads the line a scheduled task's turn opens with.
const scheduledRunMark = "✻"

// newScheduledRun draws the prompt a scheduled task sent as a line naming the task, not as the user's message, with the prompt behind it.
func newScheduledRun(run *serverapi.ScheduledRun, prompt string) *noticeItem {
	text := "Started by a /loop wakeup"
	if run.TaskId != "" {
		text = "Started by scheduled task " + run.TaskId
	}
	return &noticeItem{mark: scheduledRunMark, text: text, style: dimStyle, detail: strings.TrimSpace(prompt)}
}

func (n *noticeItem) setCollapsed(v bool)  { n.opened = !v }
func (n *noticeItem) isCollapsed() bool    { return !n.opened }
func (n *noticeItem) canCollapse(int) bool { return n.detail != "" }

func (n *noticeItem) headerRows(width int) int {
	return strings.Count(n.wrapped(width), "\n") + 1
}

func (n *noticeItem) wrapped(width int) string {
	return ansi.Wrap(n.text, max(width-stepIndent, 1), "")
}

func (n *noticeItem) render(width int) []string {
	lead := strings.Repeat(" ", stepIndent)
	if n.mark != "" {
		lead = n.style.Render(n.mark) + " "
	}
	out := hangLines(lead, styledLines(n.style, "", n.wrapped(width)))
	closeRowLinks(out)
	if n.detail == "" || !n.opened {
		return out
	}
	indent := strings.Repeat(" ", noticeDetailIndent)
	return append(out, styledLines(plainStyle, indent, RenderMarkdown(n.detail, max(width-noticeDetailIndent, 1)))...)
}

// taskNoticeItem is a background agent's or command's line in the main transcript, opening to what it delivered.
type taskNoticeItem struct {
	notice subagentNotice
	color  string // the child's, which a rebuilt line takes once the child registers
	opened bool
}

func (t *taskNoticeItem) setCollapsed(v bool)      { t.opened = !v }
func (t *taskNoticeItem) isCollapsed() bool        { return !t.opened }
func (t *taskNoticeItem) canCollapse(int) bool     { return t.notice.body != "" }
func (t *taskNoticeItem) headerRows(width int) int { return len(t.headerLines(width)) }

func (t *taskNoticeItem) render(width int) []string {
	out := t.headerLines(width)
	if t.notice.body == "" || !t.opened {
		return out
	}
	indent := strings.Repeat(" ", noticeDetailIndent)
	if t.notice.monitor {
		return append(out, styledLines(plainStyle, indent, ansi.Wrap(t.notice.body, max(width-noticeDetailIndent, 1), ""))...)
	}
	return append(out, styledLines(plainStyle, indent, RenderMarkdown(t.notice.body, max(width-noticeDetailIndent, 1)))...)
}

func (t *taskNoticeItem) headerLines(width int) []string {
	mark, text := t.line()
	return hangLines(mark+" ", strings.Split(ansi.Wrap(text, max(width-stepIndent, 1), ""), "\n"))
}

// hangLines leads the first line with a step's dot or mark and lines the rest up under its text.
func hangLines(lead string, lines []string) []string {
	for i := range lines {
		lines[i] = lead + lines[i]
		lead = strings.Repeat(" ", stepIndent)
	}
	return lines
}

func monitorEndLine(n subagentNotice) (mark, text string) {
	text = "Monitor \"" + sanitizeLabel(n.description) + "\" "
	code, exited := strings.CutPrefix(n.end, "exited with code ")
	switch {
	case exited && code == "0":
		return stepDotStyle.Render("●"), text + "stream ended"
	case exited:
		return errorStyle.Render("●"), text + "script failed (exit " + code + ")"
	case strings.HasPrefix(n.end, "expired"):
		return dimStyle.Render("●"), text + n.end
	}
	return errorStyle.Render("●"), text + n.end
}

// line renders ● Agent "scan the repo" finished · 2m 59s, a command's exit, or a running agent's message.
func (t *taskNoticeItem) line() (mark, text string) {
	n := t.notice
	name := styledAgentName(n.description, n.id, t.color)
	switch {
	case n.interim:
		text = dimStyle.Render("Message from ") + name
		if n.body != "" && !t.opened {
			text += dimStyle.Render(" (ctrl+o to expand)")
		}
		return dimStyle.Render("›"), text
	case n.monitor && n.end == "":
		text = "Monitor event: " + monitorEventLine(n.body) + dimStyle.Render(" · "+sanitizeLabel(n.description))
		if strings.Contains(n.body, "\n") && !t.opened {
			text += dimStyle.Render(" (ctrl+o to expand)")
		}
		return "●", text
	case n.monitor:
		return monitorEndLine(n)
	case n.shell && n.exitCode == 0:
		return stepDotStyle.Render("●"), "Background command \"" + name + "\" completed (exit code 0)"
	case n.shell:
		return errorStyle.Render("●"), "Background command \"" + name + "\" failed with exit code " + strconv.Itoa(n.exitCode)
	}
	verb, dot := "finished", stepDotStyle
	if n.stopped {
		verb, dot = "interrupted", errorStyle
	} else if n.failed {
		verb, dot = "failed", errorStyle
	}
	text = "Agent \"" + name + "\" " + verb
	if n.elapsed > 0 {
		text += dimStyle.Render(" · " + textutil.FormatDuration(n.elapsed))
	}
	return dot.Render("●"), text
}

// styledLines returns one entry per display line, or repaintItem's line accounting drifts.
func styledLines(style lipgloss.Style, indent, text string) []string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = indent + style.Render(line)
	}
	return lines
}

const compactProgressCells = 24

// compactItem's bar is indeterminate: one model round trip has no fraction to report.
type compactItem struct {
	start        time.Time
	elapsed      time.Duration // frozen once the run is cancelled
	phase        int
	spinnerFrame string
	done         bool
	cancelled    bool
	err          error
	summary      string
	expanded     bool
}

func (c *compactItem) setCollapsed(v bool)  { c.expanded = !v }
func (c *compactItem) isCollapsed() bool    { return !c.expanded }
func (c *compactItem) canCollapse(int) bool { return c.summary != "" }

// attachesUp hangs the outcome off the /compact echo once the progress block closes.
func (c *compactItem) attachesUp() bool { return c.done }

// age is the live duration while the run is going and the frozen one after.
func (c *compactItem) age() time.Duration {
	if c.elapsed > 0 {
		return c.elapsed
	}
	return time.Since(c.start).Truncate(time.Second)
}

func (c *compactItem) finish(summary string, err error) {
	c.done, c.summary, c.err = true, summary, err
}

func (c *compactItem) cancel() {
	c.elapsed = c.age()
	c.done, c.cancelled = true, true
}

func (c *compactItem) glyph() string {
	if c.spinnerFrame != "" {
		return c.spinnerFrame
	}
	return stepDotStyle.Render("●") + " "
}

// progressTrack parks the window under reduce motion, signalled by an empty spinner frame.
func (c *compactItem) progressTrack() string {
	const window = 4
	cells := make([]rune, compactProgressCells)
	for i := range cells {
		cells[i] = '▱'
	}
	head := 0
	if c.spinnerFrame != "" {
		// One short of sweeping fully off the end: a frame with nothing lit reads as a dead bar.
		head = c.phase % (compactProgressCells + window - 1)
	}
	for i := range window {
		if cell := head - i; cell >= 0 && cell < compactProgressCells {
			cells[cell] = '▰'
		}
	}
	return string(cells)
}

func (c *compactItem) render(width int) []string {
	if c.done {
		return c.outcome(width).render(width)
	}
	header := c.glyph() + activityStyle.Render("Compacting conversation…")
	meta := fmt.Sprintf("%s · esc to interrupt", c.age())
	return []string{header, "  " + toolGutterStyle.Render(c.progressTrack()) + " " + dimStyle.Render(meta)}
}

func (c *compactItem) outcome(width int) *commandAnswerItem {
	switch {
	case c.cancelled:
		return &commandAnswerItem{text: fmt.Sprintf("Compaction cancelled after %s", c.elapsed), style: dimStyle}
	case c.err != nil:
		return &commandAnswerItem{text: "Compaction failed: " + c.err.Error(), style: errorStyle}
	case c.expanded:
		summary := RenderMarkdown(c.summary, max(width-commandAnswerIndent, 1))
		return &commandAnswerItem{text: dimStyle.Render("Compacted") + "\n" + summary, style: plainStyle}
	}
	return &commandAnswerItem{text: "Compacted (ctrl+o to see full summary)", style: dimStyle}
}

// stickyHeaderer pins a one-line summary of an item to the viewport top once it scrolls away.
type stickyHeaderer interface {
	stickyLine(width int) string
}

type userItem struct {
	text     string
	fromMain bool // sent by the main session's model, not typed by the user
	// continued is derived by renderItemLines: the message right above has the same author, so this one extends its band.
	continued bool
}

func (u *userItem) attachesUp() bool { return u.continued }

func (u *userItem) render(width int) []string {
	if u.continued {
		return bandLines(highlightSlashCommands(u.text), width, plainStyle, "  ")
	}
	return messageBandLines(u.text, width)
}

// A command opens a word; matching a trailing slash lets paths like /usr/local be skipped.
var slashCommandPattern = regexp.MustCompile(`(^|[\s(\[])/[A-Za-z][A-Za-z0-9_:.-]*/?`)

// highlightSlashCommands styles only each /command's own token, since one can sit mid-sentence.
func highlightSlashCommands(text string) string {
	return slashCommandPattern.ReplaceAllStringFunc(text, func(match string) string {
		if strings.HasSuffix(match, "/") {
			return match
		}
		slash := strings.Index(match, "/")
		return match[:slash] + slashCmdStyle.Render(match[slash:])
	})
}

func messageBandLines(text string, width int) []string {
	return bandLines(highlightSlashCommands(text), width, plainStyle, "> ")
}

func pendingBandLines(text string, width int) []string {
	return bandLines(text, width, dimStyle, "> ")
}

// paintBackground, not a lipgloss background, so the band outlasts a /command's reset.
func bandLines(text string, width int, fg lipgloss.Style, prefix string) []string {
	w := max(width, 4)
	bg := bandSGR()
	var out []string
	for line := range strings.SplitSeq(text, "\n") {
		for wrapped := range strings.SplitSeq(ansi.Wrap(line, w-2, ""), "\n") {
			out = append(out, paintBackground(fg.Render(prefix+wrapped), bg, w))
			prefix = "  "
		}
	}
	return out
}

func (u *userItem) stickyLine(width int) string {
	head, rest, _ := strings.Cut(u.text, "\n")
	if strings.TrimSpace(rest) != "" {
		head += "…"
	}
	w := max(width, 4)
	return paintBackground(ansi.Truncate("> "+highlightSlashCommands(head), w, "…"), bandSGR(), w)
}

// askAnswerItem renders an answered AskUserQuestion, standing in for the suppressed raw tool call.
type askAnswerItem struct {
	lines []askAnswerLine
}

type askAnswerLine struct{ question, answer, notes string }

func (a *askAnswerItem) render(width int) []string {
	title := "User answered the question:"
	if len(a.lines) > 1 {
		title = "User answered the questions:"
	}
	out := []string{stepDotStyle.Render("●") + " " + toolNameStyle.Render(title)}
	add := func(rows string) {
		for row := range strings.SplitSeq(rows, "\n") {
			out = append(out, resultLead(len(out)-1)+toolResultStyle.Render(row))
		}
	}
	w := width - len(resultIndent)
	for _, l := range a.lines {
		answer := cmp.Or(sanitizeLabel(l.answer), "No answer")
		add("· " + wrapPanelText(sanitizeLabel(l.question)+" → "+answer, w, 2))
		if l.notes != "" {
			add("  Notes: " + wrapPanelText(sanitizeLabel(l.notes), w, 9))
		}
	}
	return out
}

// commandAnswerIndent is commandAnswerItem's gutter width, for fitting text to the columns left.
const commandAnswerIndent = 4

// commandAnswerItem hangs a command's answer off its invocation, as a `!` run's output hangs off its command.
type commandAnswerItem struct {
	text  string
	style lipgloss.Style
}

func (c *commandAnswerItem) attachesUp() bool { return true }

func commandAnswer(output string, err error) *commandAnswerItem {
	if err != nil {
		return &commandAnswerItem{text: "Error: " + err.Error(), style: errorStyle}
	}
	return &commandAnswerItem{text: output, style: lipgloss.NewStyle()}
}

func (c *commandAnswerItem) render(width int) []string {
	body := ansi.Wrap(c.text, max(width-commandAnswerIndent, 4), "")
	var out []string
	for i, line := range strings.Split(body, "\n") {
		out = append(out, resultLead(i)+c.style.Render(line))
	}
	return out
}

// planItem boxes a decided plan rather than gutter-marking it, so it reads as a document.
type planItem struct {
	plan string
	// lines caches the last render: RenderMarkdown memoizes one width, which the plan's inner width
	// would flush for every assistant item. Invalidated by width, by replacePlanItem and by reflowMarkdown.
	lines []string
	width int
}

func (p *planItem) render(width int) []string {
	if p.lines != nil && p.width == width {
		return p.lines
	}
	// A border and a padding column each side; the box must fit lineW, which truncates every line.
	body := RenderMarkdown(p.plan, max(width-4, 20))
	boxed := planBoxStyle.Width(max(width, 20)).Render(strings.TrimRight(body, "\n"))
	p.lines, p.width = strings.Split(boxed, "\n"), width
	return p.lines
}

// shellEchoItem is the `! command` line echoed when a shell shortcut runs, with its progress while it does.
type shellEchoItem struct {
	command string
	local   bool // not in this session's history: running, interrupted, or a child's
	running bool
	elapsed time.Duration // stamped by the spinner tick, so a render never reads the clock
	tail    []string
	lines   int
}

func (b *shellEchoItem) render(width int) []string {
	out := []string{shellPrefixStyle.Render("!") + " " + b.command}
	if !b.running {
		return out
	}
	elapsed := "(" + b.elapsed.Truncate(time.Second).String() + ")"
	rows, from := tailRows(b.tail, max(width-4, 1))
	if len(rows) == 0 {
		out = append(out, resultLead(0)+dimStyle.Render("Running… "+elapsed))
	}
	for i, row := range rows {
		out = append(out, resultLead(i)+dimStyle.Render(row))
	}
	if len(rows) > 0 {
		if hidden := b.lines - from; hidden > 0 {
			elapsed = "+" + plural(hidden, "line") + " " + elapsed
		}
		out = append(out, "    "+dimStyle.Render(elapsed))
	}
	if b.elapsed >= backgroundHintAfter {
		out = append(out, backgroundHint())
	}
	return out
}

// shellTailRows is as many rows as the daemon sends lines, so short lines fill them.
const shellTailRows = 5

// tailRows wraps lines to width and keeps their last shellTailRows rows, with how many lines those rows come from.
func tailRows(lines []string, width int) (rows []string, from int) {
	for i := len(lines) - 1; i >= 0 && len(rows) < shellTailRows; i-- {
		wrapped := strings.Split(ansi.Wrap(sanitizeLabel(ansi.Strip(lines[i])), width, ""), "\n")
		rows = append(wrapped[max(len(wrapped)-(shellTailRows-len(rows)), 0):], rows...)
		from++
	}
	return rows, from
}

// backgroundHintAfter keeps the ctrl+b hint off quick commands, which end before anyone could press it.
const backgroundHintAfter = 2 * time.Second

// backgroundHint offers ctrl+b under a running command, at its result's column.
func backgroundHint() string {
	return resultIndent + dimStyle.Render("("+keyLabel(globalKeys.background)+" to run in background)")
}

// resultLead hangs a result's rows off its step: the first under a ⎿, the rest in line with it.
func resultLead(row int) string {
	if row == 0 {
		return resultGutter()
	}
	return resultIndent
}

// shellOutputItem keeps the command's own ANSI, like colored git output, so it is wrapped but never restyled.
type shellOutputItem struct {
	output string
	local  bool
}

func (b *shellOutputItem) attachesUp() bool { return true }

func (b *shellOutputItem) render(width int) []string { return resultRows(b.output, width) }

type assistantItem struct {
	raw       string
	rendered  string
	streaming bool
	dotOff    bool
}

func (a *assistantItem) render(int) []string {
	body := a.rendered
	if body == "" {
		body = a.raw
	}
	return hangLines(stepDot(plainStyle, a.streaming && a.dotOff)+" ", strings.Split(body, "\n"))
}

type thinkingItem struct {
	raw       string
	rendered  string
	streaming bool
	started   time.Time
	duration  time.Duration
	collapsed bool
}

func (t *thinkingItem) setCollapsed(v bool)  { t.collapsed = v }
func (t *thinkingItem) isCollapsed() bool    { return t.collapsed }
func (t *thinkingItem) canCollapse(int) bool { return !t.streaming }

func (t *thinkingItem) render(width int) []string {
	if t.streaming {
		return t.streamingRows(width)
	}
	// A thought with no text has nothing to open, and the activity line already showed it.
	if strings.TrimSpace(t.raw) == "" {
		return nil
	}
	out := []string{thinkingStyle.Render("∴ " + t.label())}
	if t.collapsed {
		return out
	}
	return append(out, t.body(width)...)
}

// streamingRows shows a summary that opens with a heading as its newest heading alone, as Codex shows its summaries,
// so its parts replace one another instead of piling up until the thought folds.
func (t *thinkingItem) streamingRows(width int) []string {
	raw := strings.TrimSpace(t.raw)
	if !opensWithHeading(raw) {
		// An opening bold still streaming may close as a heading.
		if first, _, more := strings.Cut(raw, "\n"); !more && strings.HasPrefix(first, "**") && !strings.Contains(first[2:], "**") {
			return nil
		}
		return t.body(width)
	}
	return styledLines(thinkingStyle, strings.Repeat(" ", stepIndent), ansi.Wrap(newestThinkingHeading(raw), max(width-stepIndent, 1), ""))
}

func (t *thinkingItem) body(width int) []string {
	indent := strings.Repeat(" ", stepIndent)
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
	return styledLines(thinkingStyle, indent, ansi.Wrap(raw, max(width-stepIndent, 1), ""))
}

func (t *thinkingItem) label() string {
	if t.duration > 0 {
		return "Thought for " + formatThinkingDuration(t.duration)
	}
	return "Thought process"
}

// opensWithHeading reports a reasoning summary that opens with a heading, as Codex's do.
func opensWithHeading(raw string) bool {
	line, _, _ := strings.Cut(strings.TrimSpace(raw), "\n")
	return headingText(line) != ""
}

// newestThinkingHeading is the last heading a summary has finished.
func newestThinkingHeading(raw string) string {
	for {
		i := strings.LastIndexByte(raw, '\n')
		if h := headingText(raw[i+1:]); h != "" {
			return h
		}
		if i < 0 {
			return ""
		}
		raw = raw[:i]
	}
}

func headingText(line string) string {
	line = strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(line, "#"):
		line = strings.TrimSpace(strings.TrimLeft(line, "#"))
	case len(line) > 4 && strings.HasPrefix(line, "**") && strings.HasSuffix(line, "**"):
		line = strings.TrimSpace(line[2 : len(line)-2])
	default:
		return ""
	}
	return textutil.Clip(sanitizeLabel(line), 60)
}

// appendThinking merges back-to-back thoughts, which would otherwise stack as identical lines.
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

// collapsibleBlock's collapsed flag is derived state; collapseChoices.applyTo is its only writer.
type collapsibleBlock interface {
	setCollapsed(bool)
	isCollapsed() bool
	canCollapse(width int) bool
}

// attachedBlock drops the separator above it, which after a command reads as no reply.
type attachedBlock interface{ attachesUp() bool }

func attachesUp(it transcriptItem) bool {
	a, ok := it.(attachedBlock)
	return ok && a.attachesUp()
}

// subagentLaunchItem only grows: completions of the children it groups arrive as their own lines.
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
	out := []string{stepDotStyle.Render("●") + " " + boldStyle.Render(strconv.Itoa(len(s.rows))) +
		" background " + noun + " launched " + dimStyle.Render("(↓ to manage)")}
	for i, r := range s.rows {
		branch := "├"
		if i == len(s.rows)-1 {
			branch = "└"
		}
		desc := textutil.Clip(r.description, max(width-4, 20))
		name := boldStyle.Render(desc)
		if st, ok := agentColorStyle(r.color); ok {
			name = st.Bold(true).Render(desc)
		}
		out = append(out, "  "+toolGutterStyle.Render(branch)+" "+name)
	}
	return out
}

// subagentItem shows a Task's latest action or summary collapsed, and its whole activity feed open.
type subagentItem struct {
	description  string
	agentType    string // custom agent type; the block title when set
	actions      []string
	latestAction string
	reviewing    int // the task's running reviews, which show after its actions until their verdicts land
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
	return stepDotStyle.Render("●")
}

func (s *subagentItem) render(width int) []string {
	dot := stepDotStyle.Render("●")
	if st, ok := agentColorStyle(s.color); ok {
		dot = st.Render("●")
	}
	title := agentTitle(s.agentType)
	// Clip the model-controlled description to end in an ellipsis, not at the terminal edge.
	desc := textutil.Clip(s.description, max(width-lipgloss.Width(title)-4, 20))
	header := dot + " " + toolNameStyle.Render(title) + toolArgsStyle.Render("("+desc+")")
	gutter := resultGutter()

	if !s.collapsed {
		out := []string{header}
		for i, a := range s.actions {
			marker := ""
			if !s.done && s.reviewing == 0 && i == len(s.actions)-1 {
				marker = s.spinner() + " "
			}
			out = append(out, resultLead(i)+marker+toolResultStyle.Render(a))
		}
		switch {
		case s.done:
			out = append(out, resultLead(len(s.actions))+s.doneStyle().Render(s.completionLabel()+" ("+s.summary+")"))
		case s.reviewing > 0:
			out = append(out, resultLead(len(s.actions))+s.spinner()+" "+toolResultStyle.Render(reviewingWord(s.reviewing)))
		case len(s.actions) == 0:
			out = append(out, gutter+s.spinner()+" "+toolResultStyle.Render("working"))
		}
		return out
	}

	if s.done {
		return []string{header, gutter + s.doneStyle().Render(s.completionLabel()+" ("+s.summary+")")}
	}
	action := s.latestAction
	if s.reviewing > 0 {
		action = reviewingWord(s.reviewing)
	}
	if action == "" {
		action = "working"
	}
	hint := ""
	if len(s.actions) > 0 {
		hint = dimStyle.Render("  (ctrl+o to expand)")
	}
	return []string{header, gutter + s.spinner() + " " + toolResultStyle.Render(action) + hint}
}

// toolItem is a `● Name(args)` block with an optional diff and a `⎿ result` line once done.
type toolItem struct {
	name   string
	args   string
	callID string
	result string
	// isError also reads the result text: Bash, WebFetch and GrepSearch fail in-band with a nil
	// error, and replayed history has no flag at all.
	isError   bool
	done      bool
	collapsed bool
	started   time.Time // restarts while a prompt shows, which may be the one holding the call
	arrived   time.Time // when a live call started, holding it in the run's line for a moment; zero shows it at once
	// longRunning is set by the spinner tick once the call has run backgroundHintAfter with no prompt holding it.
	longRunning bool
	elapsed     time.Duration // stamped by the spinner tick, so a render never reads the clock
	approved    bool          // by the auto-reviewer; a person's answer stays a line of its own
	// hookModified flags args a PreToolUse hook rewrote, visibly not what the model sent.
	hookModified bool
	// planFile marks a write to the harness's plan file, whose diff the plan block below repeats.
	planFile bool
	// startLine is the 1-based file line the diff begins at (0 = unknown → no gutter).
	startLine int
	dotOff    bool
	// rows is wrappedHeader's last answer, valid for the width, header and args it wrapped.
	rows       []string
	rowsWidth  int
	rowsHeader ToolHeader
	rowsArgs   string
	// diff is editDiff's last answer, valid for diffFor; nil until the first render.
	diff    []string
	diffFor diffInputs
}

// diffInputs is everything renderEditDiff reads besides the tool's name, which never changes.
type diffInputs struct {
	args             string
	width, startLine int
	scheme           string
	dark             bool
	theme            int // themeGen: a capped diff's note is in the muted color, which can change while dark doesn't
}

func (t *toolItem) setCollapsed(v bool)        { t.collapsed = v }
func (t *toolItem) isCollapsed() bool          { return t.collapsed }
func (t *toolItem) canCollapse(width int) bool { return t.collapsible(width) }

func (t *toolItem) headerRows(width int) int { return len(t.headerLines(width)) }

func (t *toolItem) render(width int) []string {
	// An edit shows its whole diff even collapsed, since ctrl+o would expand everything else too.
	// The plan file folds: the plan block below prints the same content.
	diff := t.editDiff(width)
	edited := len(diff) > 0
	if t.planFile && t.collapsed {
		diff = nil
	}

	out := t.headerLines(width)
	if t.done && edited {
		out = append(out, resultRows(t.editOutcome(), width)...)
	}
	if t.declined() {
		// Dimmed, so an edit that was never written doesn't read as applied. Into a copy, since diff is the cache's.
		dimmed := make([]string, len(diff))
		for i, line := range diff {
			dimmed[i] = dimStyle.Render(ansi.Strip(line))
		}
		diff = dimmed
	}
	out = append(out, diff...)
	if t.done && !edited {
		// Only a groupable success folds to its summary; otherwise the body is the point.
		switch {
		case t.collapsed && (groupableTool(t.name) || t.name == "Monitor") && !t.isError:
			out = append(out, resultRows(t.resultStyle().Render(t.summary()), width)...)
		default:
			out = append(out, t.resultBody()...)
		}
	}
	return append(out, t.trailer()...)
}

// declined reports a call the user turned down or stopped, or that nobody could approve: an answer, not a failure.
func (t *toolItem) declined() bool {
	_, rejected := parseRejection(t.result)
	return rejected || serverapi.IsUnattendedToolUse(t.result) || serverapi.IsUserInterruptedTool(t.result)
}

// trailer hangs under a call alike in its block and in its run's gutter.
func (t *toolItem) trailer() []string {
	var out []string
	if t.approved {
		out = append(out, resultGutter()+dimStyle.Render("Auto-reviewer approved"))
	}
	if !t.done && t.longRunning && t.name == "Bash" {
		out = append(out, backgroundHint())
	}
	return out
}

func (t *toolItem) gutterText() string {
	if t.name == "Bash" {
		var a struct {
			Command string `json:"command"`
		}
		if json.Unmarshal([]byte(t.args), &a) == nil && a.Command != "" {
			return "$ " + displayArg(a.Command, argStyle{multiline: true})
		}
	}
	h := toolHeaderFor(t.name)
	if args := headerArgs(t.name, h.Arg, t.args); args != "" {
		return h.Label + "(" + args + ")"
	}
	return h.Label
}

// stepDot leads a reply or a tool call; off is the blink's dark phase while it runs.
func stepDot(style lipgloss.Style, off bool) string {
	if off {
		return " "
	}
	return style.Render("●")
}

// headerLines hangs "Name(args)" off the dot, capped at fsToolArgLines while collapsed.
func (t *toolItem) headerLines(width int) []string {
	rows := slices.Clone(t.wrappedHeader(width))
	if t.collapsed && len(rows) > fsToolArgLines {
		rows = append(rows[:fsToolArgLines], moreLinesNote("", len(rows)-fsToolArgLines, " (ctrl+o)"))
	}
	if t.hookModified {
		rows[len(rows)-1] += dimStyle.Render(" (args rewritten by hook)")
	}
	last := len(rows) - 1
	rows = append(rows[:last], strings.Split(lipgloss.Wrap(rows[last], max(width-stepIndent, 1), ""), "\n")...)
	return hangLines(stepDot(stepDotStyle, !t.done && t.dotOff)+" ", rows)
}

// wrappedHeader is cached: every frame and click needs it, and wrapping a heredoc is not free.
func (t *toolItem) wrappedHeader(width int) []string {
	h := toolHeaderFor(t.name)
	if t.rows != nil && t.rowsWidth == width && t.rowsHeader == h && t.rowsArgs == t.args {
		return t.rows
	}
	text := toolNameStyle.Render(h.Label)
	if args := headerArgs(t.name, h.Arg, t.args); args != "" {
		text += strings.Join(styledLines(toolArgsStyle, "", "("+args+")"), "\n")
	}
	t.rows = strings.Split(lipgloss.Wrap(text, max(width-stepIndent, 1), ""), "\n")
	t.rowsWidth, t.rowsHeader, t.rowsArgs = width, h, t.args
	return t.rows
}

// editDiff is cached: every rebuild renders every block, and highlighting a diff takes milliseconds.
func (t *toolItem) editDiff(width int) []string {
	in := diffInputs{args: t.args, width: width, startLine: t.startLine, scheme: diffSchemeName, dark: mdDark, theme: themeGen}
	if t.diff != nil && t.diffFor == in {
		return t.diff
	}
	t.diff, t.diffFor = []string{}, in
	if d := renderEditDiff(t.name, t.args, width, t.startLine); d != "" {
		t.diff = strings.Split(d, "\n")
	}
	return t.diff
}

func (t *toolItem) headerCapped(width int) bool {
	return len(t.wrappedHeader(width)) > fsToolArgLines
}

func (t *toolItem) summary() string { return toolSummary(t.name, t.args, t.result, t.isError) }

// editOutcome comes pre-rendered, since the dim result style would bleed between its bold runs.
func (t *toolItem) editOutcome() string {
	if _, rejected := parseRejection(t.result); !rejected && !t.isError && !resultFailed(t.name, t.result) && !serverapi.IsUserInterruptedTool(t.result) {
		if s := editSummary(t.name, t.args, boldText); s != "" {
			return s
		}
	}
	return t.resultStyle().Render(summarizeToolResult(t.shownResult()))
}

// blockRef keys a block by call ordinal, stable across regrouping; run means the rollup there.
type blockRef struct {
	ordinal int
	run     bool
}

// collapseChoices lives on the session, not the items, so a rebuild keeps every choice.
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

func (c *collapseChoices) clear() { c.calls, c.runs = nil, nil }

// drop forgets the choice for a block that is no longer one, and renumbers those after it.
func (c *collapseChoices) drop(ordinal int) {
	for _, choices := range []*map[int]bool{&c.calls, &c.runs} {
		kept := make(map[int]bool, len(*choices))
		for n, collapsed := range *choices {
			switch {
			case n < ordinal:
				kept[n] = collapsed
			case n > ordinal:
				kept[n-1] = collapsed
			}
		}
		*choices = kept
	}
}

// applyTo is the only writer of a block's collapsed flag.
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

func groupableTool(name string) bool {
	switch name {
	// An edit's body is the point; a viewed child's Task starts and ends batch up and a run would
	// swallow them. TodoWrite is hidden, but listed so un-hiding it cannot fold plans into a run.
	case "EditFile", "WriteFile", "TodoWrite", "Task", "Monitor":
		return false
	}
	return true
}

// appendToolBlock is shared by live and replayed transcripts, so their runs cannot drift.
func appendToolBlock(items []transcriptItem, t *toolItem) []transcriptItem {
	if !groupableTool(t.name) {
		return append(items, t)
	}
	// Thoughts between two calls fold into the run and show again when it opens.
	k := len(items)
	for k > 0 {
		if _, ok := items[k-1].(*thinkingItem); !ok {
			break
		}
		k--
	}
	if k > 0 {
		if g, ok := items[k-1].(*toolGroupItem); ok {
			g.members = append(g.members, items[k:]...)
			g.add(t)
			return items[:k]
		}
	}
	g := &toolGroupItem{}
	g.add(t)
	return append(items, g)
}

// appendApproval files an approval in the run its call joined, so it shows under the call once the run opens.
func appendApproval(items []transcriptItem, line *noticeItem) []transcriptItem {
	if k := len(items); k > 0 {
		// A verdict can arrive before its call starts, and then it answers none of a finished run's calls.
		if g, ok := items[k-1].(*toolGroupItem); ok && g.active() {
			g.members = append(g.members, line)
			return items
		}
	}
	return append(items, line)
}

// fileUnderCall files line after call as a rebuild does; an inView line ends the run there. False when call is absent.
func fileUnderCall(items []transcriptItem, call *toolItem, line *noticeItem, inView bool) ([]transcriptItem, bool) {
	for i, item := range slices.Backward(items) {
		members := []transcriptItem{item}
		g, grouped := item.(*toolGroupItem)
		if grouped {
			members = g.allMembers()
		}
		at := slices.Index(members, transcriptItem(call))
		if at < 0 {
			continue
		}
		for at++; at < len(members); at++ {
			if _, ok := members[at].(*noticeItem); !ok {
				break
			}
		}
		if grouped && !inView {
			g.members = slices.Insert(slices.Clone(members), at, transcriptItem(line))
			return items, true
		}
		var rest *toolGroupItem
		if grouped && at < len(members) {
			rest = &toolGroupItem{collapsed: g.collapsed}
			for _, m := range members[at:] {
				if t, ok := m.(*toolItem); ok {
					rest.add(t)
				} else {
					rest.members = append(rest.members, m)
				}
			}
			g.members, g.tools = slices.Clone(members[:at]), nil
			for _, m := range g.members {
				if t, ok := m.(*toolItem); ok {
					g.tools = append(g.tools, t)
				}
			}
		}
		after := []transcriptItem{line}
		switch {
		case rest == nil:
		case len(rest.tools) == 0:
			after = append(after, rest.members...)
		default:
			after = append(after, rest)
		}
		return slices.Insert(items, i+1, after...), true
	}
	return items, false
}

// toolGroupItem owns its members' layout because lineOwner maps a row to one item index.
type toolGroupItem struct {
	tools []*toolItem
	// members is the run in order, thoughts and approvals included; ordinals and the rollup count tools alone.
	members   []transcriptItem
	collapsed bool
	// shown and owners, set by render, map a row to its member so a click finds one call.
	shown  []transcriptItem
	owners []int
	lifted *toolItem // the running call under the pointer, drawn plain; only transcriptView.hover writes it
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

// holdRunningCall keeps a closed run's new call off its line's gutter for a moment, so a quick one never flashes there.
const holdRunningCall = time.Second

func (t *toolItem) held() bool {
	return !t.done && !t.arrived.IsZero() && time.Since(t.arrived) < holdRunningCall
}

// partition splits off the calls in flight, which show apart from the finished ones until they finish.
func (g *toolGroupItem) partition() (settled, live []transcriptItem) {
	for _, it := range g.allMembers() {
		if t, ok := it.(*toolItem); ok && !t.done {
			if !g.collapsed || !t.held() {
				live = append(live, t)
			}
			continue
		}
		settled = append(settled, it)
	}
	return settled, live
}

func (g *toolGroupItem) active() bool { return g.newestRunning() != nil }

func (g *toolGroupItem) render(width int) []string {
	settled, live := g.partition()
	if g.collapsed {
		// Even an opened finished call hides, or closing the run strands it; the choice is kept.
		settled = nil
	}
	g.shown = append(slices.Clip(settled), live...)

	names := make([]string, len(g.tools))
	for i, t := range g.tools {
		names[i] = t.name
	}
	newest := g.newestRunning()

	var out []string
	g.owners = nil
	// The line shows in both states and from the first call on: it is the click target, and it never steps aside.
	if text := rollupSentence(names, newest != nil); text != "" {
		line, lead := toolResultStyle.Render(text), strings.Repeat(" ", stepIndent)
		// Working, the line reads plain; closed, it takes the dot the running calls' blocks would blink.
		if newest != nil {
			line = text
			if newest.longRunning {
				line += dimStyle.Render(" · " + textutil.FormatDuration(newest.elapsed))
			}
			if g.collapsed {
				lead = stepDot(stepDotStyle, g.dotOff()) + " "
			}
		} else if n := g.failed(); n > 0 {
			line += toolResultStyle.Render(" · ") + errorStyle.Render(strconv.Itoa(n)+" failed")
		}
		for _, row := range hangLines(lead, strings.Split(lipgloss.Wrap(line, max(width-stepIndent, 1), ""), "\n")) {
			out = append(out, row)
			g.owners = append(g.owners, -1)
		}
	}

	if g.collapsed {
		// Closed, the calls in flight hang under the line, where a block of their own would read as outside the run.
		for i, it := range live {
			rows := g.gutterRows(it.(*toolItem), width)
			out = append(out, rows...)
			g.owners = append(g.owners, slices.Repeat([]int{i}, len(rows))...)
		}
	} else {
		// Top-level separators, so an open run matches the ungrouped blocks it replaced.
		body, owners := renderItemLines(settled, width)
		out = append(out, body...)
		g.owners = append(g.owners, owners...)
	}

	if len(out) == 0 && len(live) == 0 {
		// Hold a row so the separators bracket something and the line accounting holds.
		out = append(out, "  "+dimStyle.Render("(no tool calls)"))
		g.owners = append(g.owners, -1)
	}
	if g.collapsed {
		return out
	}

	// The band shows an open run's extent; clicking the shading, not a call, closes it.
	bg := bandSGR()
	for i, l := range out {
		out[i] = paintBackground(l, bg, max(width, 1))
	}

	body, owners := renderItemLines(live, width)
	if len(out) > 0 && len(body) > 0 {
		out = append(out, "")
		g.owners = append(g.owners, -1)
	}
	out = append(out, body...)
	for _, o := range owners {
		if o >= 0 {
			o += len(settled)
		}
		g.owners = append(g.owners, o)
	}

	return out
}

// newestRunning counts a call still held off the gutter, so a new call drops the last one's time at once.
func (g *toolGroupItem) newestRunning() *toolItem {
	for _, t := range slices.Backward(g.tools) {
		if !t.done {
			return t
		}
	}
	return nil
}

func (g *toolGroupItem) dotOff() bool {
	return slices.ContainsFunc(g.tools, func(t *toolItem) bool { return !t.done && t.dotOff })
}

func (g *toolGroupItem) failed() int {
	n := 0
	for _, t := range g.tools {
		if t.isError && !t.declined() && t.result != orphanedCallResult {
			n++
		}
	}
	return n
}

func (g *toolGroupItem) gutterRows(t *toolItem, width int) []string {
	style := dimStyle
	if t == g.lifted {
		style = plainStyle
	}
	rows := strings.Split(lipgloss.Wrap(t.gutterText(), max(width-len(resultIndent), 1), ""), "\n")
	more := 0
	if t.collapsed && len(rows) > fsToolArgLines {
		more = len(rows) - fsToolArgLines
		rows = rows[:fsToolArgLines]
	}
	var out []string
	for i, row := range rows {
		out = append(out, resultLead(i)+style.Render(row))
	}
	if more > 0 {
		out = append(out, moreLinesNote(resultIndent, more, " (ctrl+o)"))
	}
	if t.hookModified {
		out = append(out, resultIndent+dimStyle.Render("(args rewritten by hook)"))
	}
	return append(out, t.trailer()...)
}

// memberStart is the offset of the first row drawn by the member at offset.
func (g *toolGroupItem) memberStart(offset int) int {
	for offset > 0 && g.owners[offset-1] == g.owners[offset] {
		offset--
	}
	return offset
}

// memberAt resolves a row to its call's index in tools, or -1 for any row that is not a call's.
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

// resultGutter is the ⎿ lead-in of a tool's result, under its name.
func resultGutter() string {
	return "  " + toolGutterStyle.Render("⎿") + " "
}

// resultRows hangs a result off the ⎿, wrapped to width.
func resultRows(styled string, width int) []string {
	rows := strings.Split(lipgloss.Wrap(styled, max(width-len(resultIndent), 1), ""), "\n")
	for i := range rows {
		rows[i] = resultLead(i) + rows[i]
	}
	return rows
}

// resultBody is the output summary() cannot speak for: a failure's, or an ungroupable tool's.
func (t *toolItem) resultBody() []string {
	style := t.resultStyle()
	result := strings.TrimRight(t.shownResult(), "\n")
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
		out = append(out, resultLead(i)+style.Render(l))
	}
	if more > 0 {
		out = append(out, moreLinesNote(resultIndent, more, " (ctrl+o)"))
	}
	return out
}

// shownResult is the result as the block prints it, a call the user declined reading as a rejection.
func (t *toolItem) shownResult() string {
	if feedback, ok := parseRejection(t.result); ok {
		return rejectionText(t.name, t.args, feedback)
	}
	if serverapi.IsUnattendedToolUse(t.result) {
		return unattendedText
	}
	return t.result
}

// collapsible reports whether the block has a body worth a toggle, gating no-op clicks.
func (t *toolItem) collapsible(width int) bool {
	// A capped header is worth expanding even before the call finishes.
	if t.headerCapped(width) {
		return true
	}
	// An edit shows its whole diff, so only a plan save can fold. Decided by name: this is
	// the click path, where rendering to check costs ~600ms.
	if editDiffTool(t.name) {
		return t.planFile
	}
	if !t.done || strings.TrimSpace(t.result) == "" {
		return false
	}
	if groupableTool(t.name) && !t.isError {
		// Collapsed, any body folds to a summary line, so a toggle always changes it.
		return true
	}
	return len(strings.Split(strings.TrimRight(t.shownResult(), "\n"), "\n")) > fsToolBodyLines
}
