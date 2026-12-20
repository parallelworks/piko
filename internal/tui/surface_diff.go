package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/parallelworks/piko/serverapi"
)

// diffReadMsg carries the panel's one read of the changes.
type diffReadMsg struct {
	from *diffSurface
	diff serverapi.WorkspaceDiff
	err  error
}

// diffSurface is the /diff panel: this session's changes, git's uncommitted ones, and each recent turn's, read once as it opens.
type diffSurface struct {
	tabbedPanel
	ctx   context.Context
	svc   DiffService
	fetch listFetch
	err   error
}

func newDiffSurface(ctx context.Context, svc DiffService) *diffSurface {
	return &diffSurface{name: "diff", title: "Diff", ctx: ctx, svc: svc, fetch: newListFetch("Reading the changes…")}
}

func (d *diffSurface) open() tea.Cmd {
	ctx, svc := d.ctx, d.svc
	return d.fetch.start(func() tea.Msg {
		diff, err := svc.WorkspaceDiff(ctx)
		return diffReadMsg{from: d, diff: diff, err: err}
	})
}

func (d *diffSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case diffReadMsg:
		if msg.from == d {
			d.fetch.pending = false
			d.err = msg.err
			if msg.err == nil {
				d.tabs = diffTabs(msg.diff)
			}
		}
		return surfaceResult{}, nil
	case spinner.TickMsg:
		return surfaceResult{}, d.fetch.tick(msg)
	}
	if len(d.tabs) > 0 {
		return d.tabbedPanel.update(msg)
	}
	if k, ok := msg.(tea.KeyPressMsg); ok && key.Matches(k, diffKeys.close) {
		return surfaceResult{close: true}, nil
	}
	return surfaceResult{}, nil
}

func (d *diffSurface) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	if len(d.tabs) == 0 {
		return surfaceResult{}, nil, false
	}
	return d.tabbedPanel.mouse(msg, row)
}

// view draws the tabs once the read lands, and until then the wait or why the read failed.
func (d *diffSurface) view(width, maxHeight int) string {
	if len(d.tabs) > 0 {
		return d.tabbedPanel.view(width, maxHeight)
	}
	status := d.fetch.view()
	if d.err != nil {
		// Five rows are the blank above the title, the title, the blanks around the status, and the hint.
		status = wrapRows("Could not read the changes: "+d.err.Error(), errorStyle, width, maxHeight-5)
	}
	return "\n" + panelTitleStyle.Render(d.title) + "\n\n" + status + "\n\n" + dimStyle.Render("esc close")
}

// diffTabs are Session, then Uncommitted in a git repository, then the recent turns, newest first.
func diffTabs(diff serverapi.WorkspaceDiff) []tab {
	tabs := []tab{&diffTab{label: "Session", heading: "This session's changes", empty: "No changes yet", source: diff.Session}}
	if diff.Uncommitted != nil {
		tabs = append(tabs, &diffTab{label: "Uncommitted", heading: "Uncommitted changes (git diff HEAD)", empty: "No uncommitted changes", source: *diff.Uncommitted})
	}
	for _, turn := range diff.Turns {
		prompt, _, _ := strings.Cut(strings.TrimSpace(turn.Prompt), "\n")
		heading := fmt.Sprintf("Turn %d", turn.Number)
		if prompt != "" {
			heading += ` · "` + prompt + `"`
		}
		tabs = append(tabs, &diffTab{label: "T" + strconv.Itoa(turn.Number), heading: heading, source: turn.Diff})
	}
	return tabs
}

// diffTab lists one source's changed files, and shows the chosen file's diff.
type diffTab struct {
	label   string
	heading string
	empty   string
	source  serverapi.DiffSource
	cursor  int
	viewing bool
	scroll  lineScroll
	rows    int // the file view's window from the last draw, which paging moves by
	// The viewed file's diff, drawn at renderedWidth.
	rendered      string
	renderedWidth int
}

func (t *diffTab) title() string { return t.label }

func (t *diffTab) hint() string {
	switch {
	case t.viewing && t.scroll.limit > 0:
		return "↑/↓ scroll · esc/← back"
	case t.viewing:
		return "esc/← back"
	case len(t.source.Files) == 0:
		return "esc close"
	}
	return "↑/↓ select · enter/→ view · esc close"
}

func (t *diffTab) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	if _, ok := msg.(fsReflowMsg); ok {
		t.rendered = ""
		return surfaceResult{}, nil
	}
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return surfaceResult{}, nil
	}
	if t.viewing {
		t.fileKey(k)
		return surfaceResult{}, nil
	}
	return t.listKey(k), nil
}

func (t *diffTab) listKey(k tea.KeyPressMsg) surfaceResult {
	switch {
	case key.Matches(k, diffKeys.close):
		return surfaceResult{close: true}
	case key.Matches(k, diffKeys.pageUp, diffKeys.pageDown):
		return surfaceResult{page: k.String()}
	case key.Matches(k, diffKeys.up):
		t.cursor = max(t.cursor-1, 0)
	case key.Matches(k, diffKeys.down):
		t.cursor = max(min(t.cursor+1, len(t.source.Files)-1), 0)
	case key.Matches(k, diffKeys.view):
		if len(t.source.Files) > 0 {
			t.viewing, t.scroll, t.rendered = true, lineScroll{}, ""
		}
	}
	return surfaceResult{}
}

func (t *diffTab) fileKey(k tea.KeyPressMsg) {
	switch {
	case key.Matches(k, diffKeys.back):
		t.viewing = false
	case key.Matches(k, diffKeys.up):
		t.scroll.move(-1)
	case key.Matches(k, diffKeys.down):
		t.scroll.move(1)
	case key.Matches(k, diffKeys.pageUp):
		t.scroll.move(-t.page())
	case key.Matches(k, diffKeys.pageDown):
		t.scroll.move(t.page())
	}
}

// page is the lines a window shows between its two scroll markers, so paging skips none.
func (t *diffTab) page() int {
	return max(t.rows-2, 1)
}

// mouse scrolls a file's diff with the wheel; over the list the wheel stays the transcript's.
func (t *diffTab) mouse(msg tea.MouseMsg, _ int) (surfaceResult, tea.Cmd, bool) {
	wheel, ok := msg.(tea.MouseWheelMsg)
	if !ok || !t.viewing {
		return surfaceResult{}, nil, false
	}
	switch wheel.Mouse().Button {
	case tea.MouseWheelUp:
		t.scroll.move(-1)
	case tea.MouseWheelDown:
		t.scroll.move(1)
	}
	return surfaceResult{}, nil, true
}

func (t *diffTab) body(width, height int) string {
	if t.viewing {
		return t.fileBody(width, height)
	}
	return t.listBody(width, height)
}

func (t *diffTab) listBody(width, height int) string {
	var b strings.Builder
	b.WriteString(wrapRows(t.heading, dimStyle, width, diffHeadingRows) + "\n")
	files := t.source.Files
	switch {
	case t.source.Error != "":
		b.WriteString("\n")
		b.WriteString(wrapRows(t.source.Error, errorStyle, width, height-strings.Count(b.String(), "\n")) + "\n")
		return b.String()
	case len(files) == 0:
		b.WriteString("\n" + dimStyle.Render(t.empty) + "\n")
		return b.String()
	}
	added, removed := 0, 0
	for _, f := range files {
		added, removed = added+f.Added, removed+f.Removed
	}
	b.WriteString(dimStyle.Render(plural(len(files), "file")+" changed") + " " + lineCounts(added, removed) + "\n\n")
	// Two rows stay for the scroll markers.
	budget := height - strings.Count(b.String(), "\n") - 2
	if t.source.More > 0 {
		budget--
	}
	start, end := visibleWindow(len(files), t.cursor, budget)
	if start > 0 {
		b.WriteString(moreAboveLine(start))
	}
	for i := start; i < end; i++ {
		meta := fileCounts(files[i])
		room := max(width-lipgloss.Width(pickerPointer)-lipgloss.Width(meta)-2, 8)
		b.WriteString(listRow(leftTruncate(sanitizeLabel(files[i].Path), room), i == t.cursor) + "  " + meta + "\n")
	}
	if end < len(files) {
		b.WriteString(moreBelowLine(len(files) - end))
	}
	if t.source.More > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("  and %s not listed", plural(t.source.More, "more file"))) + "\n")
	}
	return b.String()
}

func (t *diffTab) fileBody(width, height int) string {
	f := t.source.Files[t.cursor]
	meta := fileCounts(f)
	head := boldStyle.Render(leftTruncate(sanitizeLabel(f.Path), max(width-lipgloss.Width(meta)-2, 8))) + "  " + meta
	if len(f.Hunks) == 0 {
		return head + "\n\n" + dimStyle.Render("No lines to show")
	}
	if t.rendered == "" || t.renderedWidth != width {
		t.rendered, t.renderedWidth = renderFileDiff(f.Path, f.Hunks, width), width
	}
	t.rows = height - 2
	return head + "\n\n" + t.scroll.window(t.rendered, t.rows)
}

// fileCounts is a file's status and line counts: "new +3", "+5 −2", "deleted −4" or "binary".
func fileCounts(f serverapi.DiffFile) string {
	var parts []string
	switch f.Status {
	case serverapi.DiffAdded:
		parts = append(parts, dimStyle.Render("new"))
	case serverapi.DiffDeleted:
		parts = append(parts, dimStyle.Render("deleted"))
	}
	switch {
	case f.Binary:
		parts = append(parts, dimStyle.Render("binary"))
	case f.Large:
		parts = append(parts, dimStyle.Render("too large to show"))
	default:
		if counts := lineCounts(f.Added, f.Removed); counts != "" {
			parts = append(parts, counts)
		}
	}
	return strings.Join(parts, " ")
}

func lineCounts(added, removed int) string {
	var parts []string
	if added > 0 {
		parts = append(parts, successStyle.Render(fmt.Sprintf("+%d", added)))
	}
	if removed > 0 {
		parts = append(parts, removedStyle.Render(fmt.Sprintf("−%d", removed)))
	}
	return strings.Join(parts, " ")
}

// diffHeadingRows caps a tab's heading, so a long prompt leaves the file list its room.
const diffHeadingRows = 3

// wrapRows word-wraps s to width in style, keeping at most rows rows and ending the last with "…" when it cuts some.
func wrapRows(s string, style lipgloss.Style, width, rows int) string {
	lines := strings.Split(wrapPanelText(sanitizeLabel(s), width, 0), "\n")
	if rows = max(rows, 1); len(lines) > rows {
		lines = lines[:rows]
		lines[rows-1] = ansi.Truncate(strings.TrimRight(lines[rows-1], " "), width-1, "") + "…"
	}
	for i, line := range lines {
		lines[i] = style.Render(line)
	}
	return strings.Join(lines, "\n")
}

// leftTruncate keeps a path's end, where its file name is, within width cells.
func leftTruncate(s string, width int) string {
	if over := ansi.StringWidth(s) - width; over > 0 {
		return "…" + ansi.TruncateLeft(s, over+1, "")
	}
	return s
}
