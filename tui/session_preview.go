package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// sessionPreview is a read-only render of a saved session, as a resume would
// show it minus the prompt box: the resume picker's ctrl+t peek, and the
// snapshot of a task another host is running.
type sessionPreview struct {
	title    string
	items    []HistoryItem // raw history; rebuilt into lines when invalidated
	err      bool
	model    string
	banner   string
	lines    []string
	width    int // 0 until lines has been rendered; reset to invalidate
	scroll   int
	atBottom bool // pending: land at the tail once lines exists (like a resume)
	expanded bool // tool blocks expanded via ctrl+o
}

// newSessionPreview reads sel's history; a session with no stored model
// renders with fallbackModel, as a resume of it would.
func newSessionPreview(svc SessionService, sel SessionInfo, banner, fallbackModel string) sessionPreview {
	items, err := svc.SessionHistory(sel.Id)
	model := sel.Model
	if model == "" {
		model = fallbackModel
	}
	return sessionPreview{title: sel.Title(), items: items, err: err != nil, model: model, banner: banner, atBottom: true}
}

// scrollKey moves or re-renders the preview, reporting whether msg was one
// of its keys.
func (v *sessionPreview) scrollKey(msg tea.KeyPressMsg, budget int) bool {
	switch {
	case key.Matches(msg, previewKeys.up):
		v.scroll--
	case key.Matches(msg, previewKeys.down):
		v.scroll++
	case key.Matches(msg, previewKeys.pageUp):
		v.scroll -= max(budget/2, 1)
	case key.Matches(msg, previewKeys.pageDown):
		v.scroll += max(budget/2, 1)
	case key.Matches(msg, previewKeys.top):
		v.scroll = 0
	case key.Matches(msg, previewKeys.bottom):
		v.scroll = len(v.lines)
	case key.Matches(msg, previewKeys.tools):
		v.expanded = !v.expanded
		v.width = 0
	default:
		return false
	}
	v.clamp(budget)
	return true
}

func (v *sessionPreview) wheel(msg tea.MouseMsg, budget int) {
	if e, ok := msg.(tea.MouseWheelMsg); ok {
		switch e.Mouse().Button {
		case tea.MouseWheelUp:
			v.scroll -= wheelStep
		case tea.MouseWheelDown:
			v.scroll += wheelStep
		}
		v.clamp(budget)
	}
}

func (v *sessionPreview) clamp(visible int) {
	v.scroll = max(min(v.scroll, len(v.lines)-visible), 0)
}

// body renders up to budget lines at width.
func (v *sessionPreview) body(width, budget int) string {
	if v.err {
		return dimStyle.Render("  (failed to load session)") + "\n"
	}
	if len(v.items) == 0 {
		return dimStyle.Render("  (no message content)") + "\n"
	}
	// Resizes invalidate through the reflow debounce, so a drag doesn't re-run glamour per width.
	if v.width == 0 {
		w := max(width-2, 20)
		v.lines = renderPreviewLines(v.items, v.banner, v.model, w, v.expanded)
		v.width = w
	}
	if v.atBottom {
		// Land at the tail, where the conversation left off, not at the banner.
		v.scroll = len(v.lines)
		v.atBottom = false
	}
	v.clamp(budget)
	start := v.scroll
	end := min(start+budget, len(v.lines))
	var b strings.Builder
	if start > 0 {
		b.WriteString(moreAboveLine(start))
	}
	for i := start; i < end; i++ {
		b.WriteString(v.lines[i] + "\n")
	}
	if end < len(v.lines) {
		b.WriteString(moreBelowLine(len(v.lines) - end))
	}
	return b.String()
}

// renderPreviewLines renders a session's history the way a resume would show it.
func renderPreviewLines(history []HistoryItem, banner, model string, width int, expanded bool) []string {
	var items []transcriptItem
	if banner != "" {
		items = append(items, &bannerItem{text: banner})
	}
	items = append(items, buildTranscriptItems(history, model, "", width, "", nil)...)
	collapseChoices{}.applyTo(items, !expanded)
	lines, _ := renderItemLines(items, width)
	return lines
}

// snapshotSurface shows a task another host is running, read-only: this
// daemon cannot attach a session whose lease another holds.
type snapshotSurface struct {
	preview sessionPreview
	host    string
	height  int
}

func newSnapshotSurface(svc SessionService, sel SessionInfo, banner, model string) *snapshotSurface {
	return &snapshotSurface{preview: newSessionPreview(svc, sel, banner, model), host: sel.LiveHost}
}

func (*snapshotSurface) fullScreen() {}

func (*snapshotSurface) bindings() []key.Binding {
	return []key.Binding{previewKeys.back, previewKeys.up, previewKeys.down, previewKeys.pageUp, previewKeys.pageDown, previewKeys.top, previewKeys.bottom, previewKeys.tools}
}

// budget leaves the three head lines, both scroll markers and the footer.
func (s *snapshotSurface) budget() int { return max(s.height-6, 3) }

func (s *snapshotSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if key.Matches(msg, previewKeys.back) || msg.String() == "left" {
			return surfaceResult{close: true}, nil
		}
		s.preview.scrollKey(msg, s.budget())
	case fsReflowMsg:
		s.preview.width = 0
	}
	return surfaceResult{}, nil
}

func (s *snapshotSurface) mouse(msg tea.MouseMsg, _ int) (surfaceResult, tea.Cmd, bool) {
	s.preview.wheel(msg, s.budget())
	return surfaceResult{}, nil, true
}

func (s *snapshotSurface) view(width, height int) string {
	s.height = height
	where := "another host"
	if s.host != "" {
		where = s.host
	}
	head := "  " + boldStyle.Render(sanitizeLabel(s.preview.title)) + "\n  " +
		dimStyle.Render("Read-only snapshot: this task is live on "+where+".") + "\n\n"
	lines := strings.Split(strings.TrimSuffix(head+s.preview.body(width, s.budget()), "\n"), "\n")
	for len(lines) < height-1 {
		lines = append(lines, "")
	}
	lines = lines[:max(height-1, 0)]
	footer := "  " + keyHint("esc", "back") + "  " + keyHint("↑/↓", "scroll") + "  " + keyHint("ctrl+o", "tools")
	return strings.Join(append(lines, footer), "\n")
}
