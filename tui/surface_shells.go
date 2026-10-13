package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// shellsRefreshEvery is how often the open panel reads the running commands again, so a stop or exit shows.
const shellsRefreshEvery = time.Second

const shellOutputLines = 10

// shellCommandLimit clips a long command in the details, which would otherwise push its output off screen.
const shellCommandLimit = 280

type shellsListedMsg struct {
	from   *shellsSurface
	shells []serverapi.Shell
	err    error
}

type shellOutputMsg struct {
	from *shellsSurface
	id   string
	out  serverapi.ShellOutput
}

type shellsTickMsg struct{ from *shellsSurface }

// shellsSurface is /tasks: the background commands still running, and one command's details.
type shellsSurface struct {
	ctx    context.Context
	svc    ShellService
	now    func() time.Time
	want   string            // the command /tasks named, whose details open first
	shells []serverapi.Shell // newest first
	listed bool
	err    error
	cursor int
	detail string // the command whose details show; "" for the list
	direct bool   // opened on the details, so going back with nothing else to list closes the panel
	output *serverapi.ShellOutput
}

func newShellsSurface(ctx context.Context, svc ShellService, want string) *shellsSurface {
	return &shellsSurface{ctx: ctx, svc: svc, now: time.Now, want: want}
}

func (*shellsSurface) id() string { return "tasks" }

// open starts the panel's one refresh loop, which ends when a closed panel stops getting its ticks.
func (s *shellsSurface) open() tea.Cmd { return tea.Batch(s.list(), s.tick()) }

func (s *shellsSurface) tick() tea.Cmd {
	return tea.Tick(shellsRefreshEvery, func(time.Time) tea.Msg { return shellsTickMsg{from: s} })
}

func (s *shellsSurface) list() tea.Cmd {
	svc, ctx := s.svc, s.ctx
	return func() tea.Msg {
		shells, err := svc.Shells(ctx)
		return shellsListedMsg{from: s, shells: shells, err: err}
	}
}

func (s *shellsSurface) readOutput() tea.Cmd {
	if s.detail == "" {
		return nil
	}
	svc, ctx, id := s.svc, s.ctx, s.detail
	return func() tea.Msg {
		out, err := svc.ShellOutput(ctx, id)
		if err != nil {
			return nil
		}
		return shellOutputMsg{from: s, id: id, out: out}
	}
}

func (s *shellsSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if s.detail != "" {
			return s.detailKey(msg)
		}
		return s.listKey(msg)
	case shellsListedMsg:
		if msg.from != s {
			return surfaceResult{}, nil
		}
		return s.takeListing(msg)
	case shellsTickMsg:
		if msg.from != s {
			return surfaceResult{}, nil
		}
		return surfaceResult{}, tea.Batch(s.list(), s.tick())
	case shellOutputMsg:
		if msg.from == s && msg.id == s.detail {
			s.output = &msg.out
		}
	}
	return surfaceResult{}, nil
}

// takeListing's first read decides whether the panel opens on a command's details.
func (s *shellsSurface) takeListing(msg shellsListedMsg) (surfaceResult, tea.Cmd) {
	s.err = msg.err
	if msg.err != nil {
		return surfaceResult{}, nil
	}
	selected := s.selected()
	s.shells = slices.SortedStableFunc(slices.Values(msg.shells), func(a, b serverapi.Shell) int { return b.Started.Compare(a.Started) })
	if i := s.indexOf(selected); i >= 0 {
		s.cursor = i
	}
	s.cursor = max(min(s.cursor, len(s.shells)-1), 0)
	if !s.listed {
		s.listed = true
		switch {
		case s.indexOf(s.want) >= 0:
			s.showDetail(s.want, true)
		case len(s.shells) == 1:
			s.showDetail(s.shells[0].ID, true)
		}
	}
	if s.detail != "" && s.indexOf(s.detail) < 0 {
		if res := s.back(); res.close {
			return res, nil
		}
	}
	return surfaceResult{}, s.readOutput()
}

func (s *shellsSurface) indexOf(id string) int {
	return slices.IndexFunc(s.shells, func(sh serverapi.Shell) bool { return sh.ID == id })
}

func (s *shellsSurface) selected() string {
	if s.cursor < 0 || s.cursor >= len(s.shells) {
		return ""
	}
	return s.shells[s.cursor].ID
}

func (s *shellsSurface) showDetail(id string, direct bool) {
	s.detail, s.direct, s.output, s.cursor = id, direct, nil, s.indexOf(id)
}

// back leaves the details for the list, or closes the panel when it opened on them and there's nothing else to list.
func (s *shellsSurface) back() surfaceResult {
	others := len(s.shells)
	if s.indexOf(s.detail) >= 0 {
		others--
	}
	if s.direct && others == 0 {
		return surfaceResult{close: true}
	}
	s.detail, s.direct, s.output = "", false, nil
	return surfaceResult{}
}

func (s *shellsSurface) stop(id string) tea.Cmd {
	if id == "" {
		return nil
	}
	svc, ctx := s.svc, s.ctx
	return func() tea.Msg {
		// The read after it shows whether it stopped.
		_ = svc.StopShell(ctx, id)
		shells, err := svc.Shells(ctx)
		return shellsListedMsg{from: s, shells: shells, err: err}
	}
}

func (s *shellsSurface) listKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, shellsKeys.page):
		return surfaceResult{page: msg.String()}, nil
	case key.Matches(msg, shellsKeys.close):
		return surfaceResult{close: true}, nil
	case key.Matches(msg, shellsKeys.up):
		s.cursor = max(s.cursor-1, 0)
	case key.Matches(msg, shellsKeys.down):
		s.cursor = max(min(s.cursor+1, len(s.shells)-1), 0)
	case key.Matches(msg, shellsKeys.view):
		if id := s.selected(); id != "" {
			s.showDetail(id, false)
			return surfaceResult{}, s.readOutput()
		}
	case key.Matches(msg, shellsKeys.stop):
		return surfaceResult{}, s.stop(s.selected())
	}
	return surfaceResult{}, nil
}

func (s *shellsSurface) detailKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, shellsKeys.page):
		return surfaceResult{page: msg.String()}, nil
	case key.Matches(msg, shellsKeys.back):
		return s.back(), nil
	case key.Matches(msg, shellsKeys.dismiss):
		return surfaceResult{close: true}, nil
	case key.Matches(msg, shellsKeys.stop):
		return surfaceResult{}, s.stop(s.detail)
	}
	return surfaceResult{}, nil
}

// view keeps the budget's last row for the blank above the hint, which clampLines counts.
func (s *shellsSurface) view(width, maxHeight int) string {
	w := lineWidth(width)
	body, hint := s.listView(w, maxHeight-1), "↑/↓ select · enter view · x stop · esc close"
	if s.detail != "" {
		body, hint = s.detailView(w, maxHeight-1), "← back · x stop · esc close"
	} else if len(s.shells) == 0 {
		hint = "esc close"
	}
	return panelRule(width) + "\n\n" + clampLines(body, maxHeight) + "\n" + dimStyle.Render("  "+hint)
}

func (s *shellsSurface) listView(w, rows int) string {
	var out strings.Builder
	out.WriteString("  " + boldStyle.Render("Background") + "\n")
	if len(s.shells) > 0 {
		out.WriteString("  " + dimStyle.Render(plural(len(s.shells), "active shell")) + "\n")
	}
	out.WriteString("\n")
	if s.err != nil {
		out.WriteString(errorStyle.Render("  "+sanitizeLabel(s.err.Error())) + "\n")
	}
	if s.listed && len(s.shells) == 0 {
		out.WriteString(dimStyle.Render("  No tasks currently running") + "\n")
		return out.String()
	}
	start, end := visibleWindow(len(s.shells), s.cursor, rows-strings.Count(out.String(), "\n")-2)
	if start > 0 {
		out.WriteString(moreAboveLine(start))
	}
	const meta = "  running"
	for i := start; i < end; i++ {
		marker := "  "
		if i == s.cursor {
			marker = "> "
		}
		command := ansi.Truncate(sanitizeLabel(s.shells[i].Command), max(w-lipgloss.Width(marker+meta), 8), "…")
		row := marker + command
		if i == s.cursor {
			row = boldStyle.Render(row)
		}
		out.WriteString(row + dimStyle.Render(meta) + "\n")
	}
	if end < len(s.shells) {
		out.WriteString(moreBelowLine(len(s.shells) - end))
	}
	return out.String()
}

// detailView shrinks the output box to fit rows.
func (s *shellsSurface) detailView(w, rows int) string {
	i := s.indexOf(s.detail)
	if i < 0 {
		return ""
	}
	sh := s.shells[i]
	var out strings.Builder
	out.WriteString("  " + boldStyle.Render("Shell details") + "\n\n")
	out.WriteString("  " + boldStyle.Render("Status:") + " running\n")
	out.WriteString("  " + boldStyle.Render("Runtime:") + " " + formatAgentDuration(s.now().Sub(sh.Started)) + "\n")
	command := wrapPanelText(ansi.Truncate(sanitizeLabel(sh.Command), shellCommandLimit, "…"), w, len("  Command: "))
	out.WriteString("  " + boldStyle.Render("Command:") + " " + command + "\n\n")
	out.WriteString("  " + boldStyle.Render("Output:") + "\n")
	switch {
	case s.output == nil:
		out.WriteString(dimStyle.Render("  Loading output…") + "\n")
	case s.output.Content == "":
		out.WriteString(dimStyle.Render("  No output available") + "\n")
	default:
		// The box's two borders and the line under it.
		fit := min(max(rows-strings.Count(out.String(), "\n")-3, 1), shellOutputLines)
		lines := lastLines(s.output.Content, fit)
		out.WriteString(outputBox(lines, fit, max(w-4, 10)))
		shown := "Showing " + plural(len(lines), "line")
		if s.output.Bytes > len(s.output.Content) {
			shown += " of " + formatSize(s.output.Bytes)
		}
		out.WriteString("  " + dimStyle.Italic(true).Render(shown) + "\n")
	}
	return out.String()
}

// lastLines keeps the newest n non-empty lines, made safe to draw.
func lastLines(content string, n int) []string {
	var lines []string
	for l := range strings.SplitSeq(strings.ToValidUTF8(content, ""), "\n") {
		// Progress output rewrites its line with \r, so only what follows the last one is on screen.
		l = strings.TrimSuffix(l, "\r")
		l = l[strings.LastIndexByte(l, '\r')+1:]
		if l = sanitizeLabel(ansi.Strip(l)); strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	return lines[max(len(lines)-n, 0):]
}

// outputBox frames lines in a rounded box height rows tall, so the details don't jump as output arrives.
func outputBox(lines []string, height, width int) string {
	inner := width - 4
	var b strings.Builder
	b.WriteString("  ╭" + strings.Repeat("─", inner+2) + "╮\n")
	for i := range height {
		line := ""
		if i < len(lines) {
			line = ansi.Truncate(lines[i], inner, "…")
		}
		b.WriteString("  │ " + line + strings.Repeat(" ", inner-lipgloss.Width(line)) + " │\n")
	}
	b.WriteString("  ╰" + strings.Repeat("─", inner+2) + "╯\n")
	return b.String()
}

func formatSize(n int) string {
	size, unit := float64(n)/1024, "KB"
	for _, next := range []string{"MB", "GB"} {
		if size < 1024 {
			break
		}
		size, unit = size/1024, next
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", size), ".0") + unit
}
