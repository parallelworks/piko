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
}

func (n *noticeItem) render(int) []string {
	lines := strings.Split(n.text, "\n")
	for i, l := range lines {
		lines[i] = n.style.Render(l)
	}
	return lines
}

type userItem struct{ text string }

func (u *userItem) render(width int) []string {
	out := []string{userPrefixStyle.Render("you")}
	for line := range strings.SplitSeq(u.text, "\n") {
		out = append(out, strings.Split(ansi.Wrap(line, max(width, 1), ""), "\n")...)
	}
	return out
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
