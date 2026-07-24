package tui

import (
	"strings"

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

// fsToolBodyLines caps a collapsed tool block's body before the "+N more" note.
const fsToolBodyLines = 12

type bannerItem struct{ text string }

func (b *bannerItem) render(int) []string {
	return strings.Split(b.text, "\n")
}

type noticeItem struct {
	text  string
	style lipgloss.Style
	local bool // written by the UI, not derived from the conversation history
}

func (n *noticeItem) render(int) []string {
	lines := strings.Split(n.text, "\n")
	for i, l := range lines {
		lines[i] = n.style.Render(l)
	}
	return lines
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
	out := []string{userPrefixStyle.Render(header)}
	w := max(width, 4)
	if u.fromMain {
		// The leader's relayed prompts stay plain so the band keeps meaning
		// "a person typed this".
		for line := range strings.SplitSeq(u.text, "\n") {
			out = append(out, strings.Split(ansi.Wrap(line, w, ""), "\n")...)
		}
		return out
	}
	// The user's own words sit on an edge-to-edge background band with a
	// breathing row above and below.
	bandStyle := userBandStyle()
	band := func(s string) string {
		if pad := w - ansi.StringWidth(s); pad > 0 {
			s += strings.Repeat(" ", pad)
		}
		return bandStyle.Render(s)
	}
	out = append(out, band(""))
	// A "> " prompt opens the message; continuation lines hang under it.
	prefix := "> "
	for line := range strings.SplitSeq(u.text, "\n") {
		for wrapped := range strings.SplitSeq(ansi.Wrap(line, w-2, ""), "\n") {
			out = append(out, band(prefix+wrapped))
			prefix = "  "
		}
	}
	return append(out, band(""))
}

// stickyLine is the one-line pinned form of the message: its first line on the
// message band (plain for a relayed main prompt), ellipsized when it overflows
// the row or the message continues on lines the pin can't show.
func (u *userItem) stickyLine(width int) string {
	head, rest, _ := strings.Cut(u.text, "\n")
	if strings.TrimSpace(rest) != "" {
		head += "…"
	}
	w := max(width, 4)
	if u.fromMain {
		return ansi.Truncate("main  "+head, w, "…")
	}
	s := ansi.Truncate("> "+head, w, "…")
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
	line := "    " + toolGutterStyle.Render("⎿") + " " + toolResultStyle.Render("· "+q+" → "+a.answer)
	return []string{header, line}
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

// turnHeaderItem opens the assistant's section of a turn whose first visible
// action is a tool call, so tool blocks never read as part of the user's
// message above them.
type turnHeaderItem struct{ model string }

func (h *turnHeaderItem) render(int) []string { return []string{aiPrefixStyle.Render(h.model)} }

// collapsibleBlock is a transcript item whose body can be expanded or collapsed
// (tool output, subagent activity). ctrl+o and a click toggle the block.
type collapsibleBlock interface {
	toggleCollapsed()
	canCollapse(width int) bool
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

func (s *subagentItem) toggleCollapsed()     { s.collapsed = !s.collapsed }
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
	name      string
	args      string
	result    string
	isError   bool
	done      bool
	collapsed bool
	// startLine is the 1-based file line the diff begins at (0 = unknown → no gutter).
	startLine int
}

func (t *toolItem) toggleCollapsed()           { t.collapsed = !t.collapsed }
func (t *toolItem) canCollapse(width int) bool { return t.collapsible(width) }

func (t *toolItem) render(width int) []string {
	header := "  " + toolDotStyle.Render("●") + " " + toolNameStyle.Render(t.name)
	if s := summarizeToolArgs(t.args); s != "" {
		header += toolArgsStyle.Render("(" + s + ")")
	}

	// Collapse truncates the diff only; the result line is always kept so the
	// outcome stays visible in a collapsed block.
	var diff []string
	if d := renderEditDiff(t.name, t.args, width, t.startLine); d != "" {
		diff = strings.Split(d, "\n")
	}
	if t.collapsed && len(diff) > fsToolBodyLines {
		more := len(diff) - fsToolBodyLines
		diff = append(diff[:fsToolBodyLines:fsToolBodyLines], moreLinesNote(more, " (ctrl+o)"))
	}

	out := append([]string{header}, diff...)
	if t.done {
		// Edit tools already show the change as a diff, so their gutter stays a
		// one-line summary. Every other tool records its full output in the
		// transcript, collapsed to fsToolBodyLines until expanded with Ctrl+O.
		if len(diff) > 0 {
			out = append(out, t.resultGutter()+t.resultStyle().Render(summarizeToolResult(t.result)))
		} else {
			out = append(out, t.resultBody()...)
		}
	}
	return out
}

func (t *toolItem) resultStyle() lipgloss.Style {
	if t.isError {
		return errorStyle
	}
	return toolResultStyle
}

func (t *toolItem) resultGutter() string {
	return "    " + toolGutterStyle.Render("⎿") + " "
}

// resultBody renders a tool's full recorded output under the ⎿ gutter, aligning
// continuation lines and collapsing to fsToolBodyLines with a "+N more" note.
func (t *toolItem) resultBody() []string {
	style := t.resultStyle()
	result := strings.TrimRight(t.result, "\n")
	if strings.TrimSpace(result) == "" {
		return []string{t.resultGutter() + style.Render("(no output)")}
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
			prefix = t.resultGutter()
		}
		out = append(out, prefix+style.Render(l))
	}
	if more > 0 {
		out = append(out, moreLinesNote(more, " (ctrl+o)"))
	}
	return out
}

// collapsible reports whether the diff or recorded output is long enough to
// warrant a Ctrl+O toggle; used to seed the default collapse state and to skip
// no-op toggles. Measure at the same width render() uses so the seed and the
// click gate agree.
func (t *toolItem) collapsible(width int) bool {
	if diff := renderEditDiff(t.name, t.args, width, t.startLine); diff != "" {
		return len(strings.Split(diff, "\n")) > fsToolBodyLines
	}
	if result := strings.TrimRight(t.result, "\n"); strings.TrimSpace(result) != "" {
		return len(strings.Split(result, "\n")) > fsToolBodyLines
	}
	return false
}
