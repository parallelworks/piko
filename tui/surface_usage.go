package tui

import (
	"context"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type usageLoadedMsg struct {
	from *usageSurface
	text string
	err  error
}

type usageSurface struct {
	ctx    context.Context
	agent  AgentRunner
	fetch  listFetch
	cancel context.CancelFunc
	text   string
	err    error
	scroll lineScroll
	rows   int
}

func newUsageSurface(ctx context.Context, agent AgentRunner) *usageSurface {
	return &usageSurface{ctx: ctx, agent: agent, fetch: newListFetch("Fetching usage...")}
}

func (*usageSurface) id() string { return "usage" }

func (s *usageSurface) loading() bool { return s.fetch.loading() }

func (s *usageSurface) refresh() tea.Cmd {
	if s.loading() {
		return nil
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.cancel = cancel
	agent := s.agent
	return s.fetch.start(func() tea.Msg {
		defer cancel()
		text, err := agent.HandleSlashCommand(ctx, "usage", "")
		return usageLoadedMsg{from: s, text: text, err: err}
	})
}

func (s *usageSurface) closed() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

func (*usageSurface) interrupt() (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true}, nil
}

func (s *usageSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case usageLoadedMsg:
		if msg.from == s {
			s.fetch.pending = false
			s.cancel = nil
			s.text, s.err, s.scroll = sanitizePanelText(msg.text), msg.err, lineScroll{}
		}
	case spinner.TickMsg:
		return surfaceResult{}, s.fetch.tick(msg)
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, browserKeys.back, browserKeys.close):
			return surfaceResult{close: true}, nil
		case key.Matches(msg, browserKeys.refresh):
			return surfaceResult{}, s.refresh()
		case key.Matches(msg, browserKeys.up):
			s.scroll.move(-1)
		case key.Matches(msg, browserKeys.down):
			s.scroll.move(1)
		case key.Matches(msg, browserKeys.page):
			step := max(s.rows-1, 1)
			if msg.String() == "pgup" {
				step = -step
			}
			s.scroll.move(step)
		}
	}
	return surfaceResult{}, nil
}

func (s *usageSurface) mouse(msg tea.MouseMsg, _ int) (surfaceResult, tea.Cmd, bool) {
	if wheel, ok := msg.(tea.MouseWheelMsg); ok {
		switch wheel.Mouse().Button {
		case tea.MouseWheelUp:
			s.scroll.move(-wheelStep)
		case tea.MouseWheelDown:
			s.scroll.move(wheelStep)
		}
		return surfaceResult{}, nil, true
	}
	return surfaceResult{}, nil, false
}

func (s *usageSurface) view(width, maxHeight int) string {
	title, body := "Provider usage", s.text
	switch {
	case s.loading():
		body = s.fetch.view()
	case s.err != nil:
		body = errorStyle.Render("Error: " + sanitizePanelText(s.err.Error()))
	case body == "":
		body = "No usage information is available for this provider."
	default:
		if first, rest, ok := strings.Cut(body, "\n"); ok {
			title, body = first, strings.TrimSpace(rest)
		}
	}
	header := panelHeader(title, width)
	hint := wrapPanelText("↑/↓ scroll · pgup/pgdown page · ctrl+r refresh · esc close", width, 0)
	s.rows = max(maxHeight-lipgloss.Height(header)-lipgloss.Height(hint)-2, 2)
	body = indentLines(wrapPanelText(body, max(width-2, 1), 0), "  ")
	return header + "\n\n" + strings.TrimSuffix(s.scroll.window(body, s.rows), "\n") + "\n\n" + dimStyle.Render(hint)
}
