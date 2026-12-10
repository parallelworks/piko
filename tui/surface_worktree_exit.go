package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

type WorktreeExitDecision struct {
	Session  string
	Root     string
	Instance string
	Discard  bool
}

type worktreeExitSurface struct {
	session  string
	worktree serverapi.SessionWorktree
	loading  bool
	cursor   int
	scroll   int
	rows     int
}

type worktreeExitLoadedMsg struct {
	from     *worktreeExitSurface
	worktree serverapi.SessionWorktree
	err      error
}

type worktreeExitChosenMsg struct {
	from   *worktreeExitSurface
	remove bool
}

type worktreeExitCanceledMsg struct{}

func (*worktreeExitSurface) id() string { return "worktree-exit" }

func (s *worktreeExitSurface) interrupt() (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true, intent: worktreeExitCanceledMsg{}}, nil
}

func (s *worktreeExitSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return surfaceResult{}, nil
	}
	switch {
	case key.Matches(k, workspaceChoiceKeys.cancel):
		return s.interrupt()
	case !s.loading && key.Matches(k, workspaceChoiceKeys.up):
		s.cursor = 0
	case !s.loading && key.Matches(k, workspaceChoiceKeys.down):
		s.cursor = 1
	case !s.loading && key.Matches(k, previewKeys.pageUp):
		s.scroll = max(0, s.scroll-max(s.rows, 1))
	case !s.loading && key.Matches(k, previewKeys.pageDown):
		s.scroll += max(s.rows, 1)
	case !s.loading && key.Matches(k, workspaceChoiceKeys.choose):
		return s.choose(s.cursor == 1)
	case !s.loading && key.Matches(k, choiceKeys.pick):
		if i := int(k.String()[0] - '1'); i < 2 {
			return s.choose(i == 1)
		}
	}
	return surfaceResult{}, nil
}

func (s *worktreeExitSurface) choose(remove bool) (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true, intent: worktreeExitChosenMsg{from: s, remove: remove}}, nil
}

const worktreeExitScrollHint = "↑/↓ choose · enter select · PgUp/PgDn scroll · esc back"

// Narrower than this, a description wraps to a sliver beside its label, so the options show their labels alone.
const worktreeExitDescribedWidth = 52

// view lays out as the other choice panels do; when the terminal is short the details scroll, then the spacing goes,
// then the hint and title, so the choices always show.
func (s *worktreeExitSurface) view(width, height int) string {
	width, height = max(width, 1), max(height, 1)
	title := panelTitleStyle.Render("Exiting worktree session")
	if s.loading {
		return fitPanel([]string{"", title, dimStyle.Render("Checking the worktree…"), "", dimStyle.Render("esc back")}, width, height)
	}
	body := s.body(width)
	opts := s.options()
	if width < worktreeExitDescribedWidth {
		for i := range opts {
			opts[i].description = ""
		}
	}
	choices := choiceSurface{cursor: s.cursor, options: opts}
	options := strings.Split(strings.TrimSuffix(choices.optionsView(width), "\n"), "\n")
	top, showTitle, gapBody, gapHint, hint := true, true, true, true, true
	chrome := func() int {
		n := len(options)
		for _, shown := range []bool{top, showTitle, gapBody, gapHint, hint} {
			if shown {
				n++
			}
		}
		return n
	}
	for _, drop := range []*bool{&top, &gapBody, &gapHint, &hint, &showTitle} {
		if height-chrome() >= 1 {
			break
		}
		*drop = false
	}
	s.rows = max(min(len(body), height-chrome()), 0)
	s.scroll = max(min(s.scroll, len(body)-s.rows), 0)
	var lines []string
	if top {
		lines = append(lines, "")
	}
	if showTitle {
		lines = append(lines, title)
	}
	lines = append(lines, body[s.scroll:s.scroll+s.rows]...)
	if gapBody {
		lines = append(lines, "")
	}
	lines = append(lines, options...)
	if gapHint {
		lines = append(lines, "")
	}
	if hint {
		text := choiceHint
		if s.rows < len(body) {
			text = worktreeExitScrollHint
		}
		lines = append(lines, dimStyle.Render(text))
	}
	return fitPanel(lines, width, height)
}

func fitPanel(lines []string, width, height int) string {
	lines = lines[:min(height, len(lines))]
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "…")
	}
	return strings.Join(lines, "\n")
}

func (s *worktreeExitSurface) options() []choiceOption {
	remove := "Deletes it"
	if s.worktree.Branch != "" {
		remove += " and the branch " + panelRow(s.worktree.Branch)
	}
	return []choiceOption{
		{label: "Keep worktree", description: "Stays at " + homePath(panelRow(s.worktree.Root))},
		{label: "Remove worktree", description: remove},
	}
}

// body is what scrolls: the summary, then git's line for each file and commit removing the worktree deletes.
func (s *worktreeExitSurface) body(width int) []string {
	lines := strings.Split(wrapText(worktreeExitSummary(s.worktree), width), "\n")
	for i, line := range lines {
		lines[i] = dimStyle.Render(line)
	}
	var rows []string
	rows = append(rows, s.worktree.Files...)
	if more := s.worktree.FileCount - len(s.worktree.Files); more > 0 {
		rows = append(rows, "… and "+plural(more, "more file"))
	}
	rows = append(rows, s.worktree.Commits...)
	if more := s.worktree.CommitCount - len(s.worktree.Commits); more > 0 {
		rows = append(rows, "… and "+plural(more, "more commit"))
	}
	if len(rows) == 0 {
		return lines
	}
	lines = append(lines, "")
	for _, r := range rows {
		lines = append(lines, "  "+panelRow(r))
	}
	return lines
}

// panelRow keeps a git-provided name, such as a file name or commit subject, on one row and free of escapes.
func panelRow(s string) string {
	return strings.ReplaceAll(sanitizePanelText(s), "\n", " ")
}

const worktreeUncheckedNote = "git couldn't check the worktree for work, so removing it may delete changes."

func worktreeExitSummary(wt serverapi.SessionWorktree) string {
	var held, parts []string
	if wt.FileCount > 0 {
		held = append(held, plural(wt.FileCount, "uncommitted file"))
	}
	if wt.CommitCount > 0 {
		held = append(held, plural(wt.CommitCount, "unpushed commit"))
	}
	switch {
	case len(held) == 2:
		parts = append(parts, "You have "+held[0]+" and "+held[1]+". All will be lost if you remove the worktree.")
	case wt.FileCount+wt.CommitCount == 1:
		parts = append(parts, "You have "+held[0]+". It will be lost if you remove the worktree.")
	case len(held) == 1:
		parts = append(parts, "You have "+held[0]+". They will be lost if you remove the worktree.")
	}
	if wt.Hook {
		parts = append(parts, "A WorktreeCreate hook made this worktree, so pw code can't tell everything removing it deletes.")
	}
	if wt.Unchecked {
		parts = append(parts, worktreeUncheckedNote)
	}
	if len(parts) == 0 {
		parts = append(parts, "This session works in a worktree. Keep it if you'll work there again, or remove it to tidy up.")
	}
	return strings.Join(parts, " ")
}

func (m FSModel) worktreeExitUnsafe() bool {
	if m.sessions[0].agent.RunningShells() > 0 || m.backgroundAgentsPending() {
		return true
	}
	for i, s := range m.sessions {
		if s.shell != nil || (i > 0 && (s.working() || s.taskRunning)) {
			return true
		}
	}
	return !m.exitStoppedTurn && m.sessions[0].turnInFlight()
}

func (m FSModel) requestExit() (tea.Model, tea.Cmd) {
	if m.worktreeExit == nil || m.sessions[0].agent.SessionId() == "" || m.worktreeExitUnsafe() {
		m.quitting = true
		return m, tea.Quit
	}
	s := &worktreeExitSurface{session: m.sessions[0].agent.SessionId(), loading: true}
	m.openSurface(s)
	return m, func() tea.Msg {
		wt, _, err := m.worktreeExit(m.ctx, s.session, m.exitStoppedTurn)
		return worktreeExitLoadedMsg{from: s, worktree: wt, err: err}
	}
}
