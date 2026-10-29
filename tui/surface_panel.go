package tui

import (
	"context"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// tab is one page of a tabbedPanel, which draws its title on the strip, pads its body and draws its hint.
type tab interface {
	update(msg tea.Msg) (surfaceResult, tea.Cmd)
	body(width, height int) string
	title() string
	hint() string
}

// tabShownMsg tells a tab it is on screen, so it can fetch what it shows.
type tabShownMsg struct{}

// tabInputElsewhereMsg tells a tab that another of its panel's tabs took a key or a click, which may have changed what it shows.
type tabInputElsewhereMsg struct{}

// tabBodyRows caps a panel's height, so a tall terminal keeps the transcript in view.
const tabBodyRows = 30

// tabbedPanel is a surface showing one of its tabs under a strip of their titles; named panels embed it.
type tabbedPanel struct {
	name   string // the panel's identity on the stack
	title  string // drawn before the labels; empty for none
	tabs   []tab
	active int
	// From the last render, which clicks measure against.
	stripRows int
	labels    []labelSpan
}

// labelSpan is where a tab's label sits: its row from the panel's top and its columns.
type labelSpan struct{ row, from, to int }

func (p *tabbedPanel) id() string { return p.name }

// show puts tab i on screen and returns the work it starts there.
func (p *tabbedPanel) show(i int) tea.Cmd {
	p.active = i
	_, cmd := p.tabs[i].update(tabShownMsg{})
	return cmd
}

func (p *tabbedPanel) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch {
		case key.Matches(k, panelKeys.next):
			return surfaceResult{}, p.show((p.active + 1) % len(p.tabs))
		case key.Matches(k, panelKeys.prev):
			return surfaceResult{}, p.show((p.active + len(p.tabs) - 1) % len(p.tabs))
		}
		p.tellOthers()
		return p.tabs[p.active].update(msg)
	}
	// A fetch may answer a tab no longer shown, so every tab hears what lands; only the shown one's result applies.
	var res surfaceResult
	cmds := make([]tea.Cmd, len(p.tabs))
	for i, t := range p.tabs {
		r, cmd := t.update(msg)
		if i == p.active {
			res = r
		}
		cmds[i] = cmd
	}
	return res, tea.Batch(cmds...)
}

func (p *tabbedPanel) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	if header := 2 + p.stripRows; row >= header {
		if c, ok := p.tabs[p.active].(clickable); ok {
			if _, click := msg.(tea.MouseClickMsg); click {
				p.tellOthers()
			}
			return c.mouse(msg, row-header)
		}
		return surfaceResult{}, nil, false
	}
	click, ok := msg.(tea.MouseClickMsg)
	if !ok {
		_, wheel := msg.(tea.MouseWheelMsg)
		return surfaceResult{}, nil, !wheel
	}
	at := click.Mouse()
	for i, l := range p.labels {
		if at.Button == tea.MouseLeft && l.row == row && at.X >= l.from && at.X < l.to {
			return surfaceResult{}, p.show(i), true
		}
	}
	return surfaceResult{}, nil, true
}

func (p *tabbedPanel) closed() {
	for _, t := range p.tabs {
		if c, ok := t.(closer); ok {
			c.closed()
		}
	}
}

func (p *tabbedPanel) tellOthers() {
	for i, t := range p.tabs {
		if i != p.active {
			t.update(tabInputElsewhereMsg{})
		}
	}
}

// view pads the shown tab's body to the tallest tab's, and its hint to the tallest hint's, up to the budget, so a short panel stays short and switching tabs never moves what sits under it.
func (p *tabbedPanel) view(width, maxHeight int) string {
	strip := p.strip(width)
	// Around the body: a blank row, the strip and a blank row above it, and a blank row and the hint below.
	room := maxHeight - 3 - len(strip)
	hintRows := p.hintRows(width)
	lines := p.bodies(width, room-hintRows)
	// A body can change its tab's hint, such as whether there is anything to scroll, so a hint that now wraps to other rows draws them again.
	if rows := p.hintRows(width); rows != hintRows {
		hintRows = rows
		lines = p.bodies(width, room-hintRows)
	}
	hint := strings.Split(wrapPanelText(p.tabs[p.active].hint(), width, 0), "\n")
	for range hintRows - len(hint) {
		lines = append(lines, "")
	}
	for i, line := range hint {
		hint[i] = dimStyle.Render(line)
	}
	return "\n" + strings.Join(strip, "\n") + "\n\n" + strings.Join(lines, "\n") + "\n\n" + strings.Join(hint, "\n")
}

// hintRows is how many rows the tallest of the tabs' hints wraps to.
func (p *tabbedPanel) hintRows(width int) int {
	rows := 1
	for _, t := range p.tabs {
		rows = max(rows, strings.Count(wrapPanelText(t.hint(), width, 0), "\n")+1)
	}
	return rows
}

// bodies draws every tab at the budget, so one that fits shows all of itself and a longer one fills it and scrolls, and returns the shown tab's lines padded to the tallest's.
func (p *tabbedPanel) bodies(width, budget int) []string {
	budget = max(min(budget, tabBodyRows), 1)
	var lines []string
	height := 1
	for i, tab := range p.tabs {
		var body []string
		if b := strings.TrimSuffix(tab.body(width, budget), "\n"); b != "" {
			body = strings.Split(b, "\n")
		}
		height = max(height, len(body))
		if i == p.active {
			lines = body
		}
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return lines
}

// strip is the panel's title and its tabs' labels, a label that doesn't fit starting the next row whole, with the switch keys on the last row when they fit.
func (p *tabbedPanel) strip(width int) []string {
	titles := make([]string, len(p.tabs))
	for i, t := range p.tabs {
		titles[i] = t.title()
	}
	rows := []string{""}
	used := 0
	if p.title != "" {
		rows[0], used = panelTitleStyle.Render(p.title), lipgloss.Width(p.title)
	}
	p.labels = p.labels[:0]
	for _, label := range tabLabels(titles, p.active) {
		gap, w := 1, lipgloss.Width(label)
		if used == 0 {
			gap = 0
		} else if used+gap+w > width {
			rows = append(rows, "")
			used, gap = 0, 0
		}
		rows[len(rows)-1] += strings.Repeat(" ", gap) + label
		p.labels = append(p.labels, labelSpan{row: len(rows), from: used + gap, to: used + gap + w})
		used += gap + w
	}
	hint := keyHint(keyLabel(panelKeys.next)+"/"+keyLabel(panelKeys.prev), "switch")
	if pad := width - used - lipgloss.Width(hint); len(p.tabs) > 1 && pad > 0 {
		rows[len(rows)-1] += strings.Repeat(" ", pad) + hint
	}
	p.stripRows = len(rows)
	return rows
}

// commandTab shows its commands' answers, asked when it first shows, again on ctrl+r, and on the next show after another tab took input.
type commandTab struct {
	name     string
	ctx      context.Context
	commands []tabCommand
	fetch    listFetch
	gen      int // the run whose answers the tab waits for; an older run's are dropped
	cancel   context.CancelFunc
	answers  []commandTabMsg
	stale    bool // another tab took input since the answers
	waiting  int
	scroll   lineScroll
	rows     int // from the last render, which paging measures against
}

type tabCommand struct {
	svc  CommandService
	name string
}

// commandTabMsg is one command's answer to a commandTab's run.
type commandTabMsg struct {
	from   *commandTab
	gen, i int
	result string
	err    error
}

func newCommandTab(ctx context.Context, name string, commands ...tabCommand) *commandTab {
	return &commandTab{name: name, ctx: ctx, commands: commands, fetch: newListFetch("Loading…")}
}

func (t *commandTab) title() string { return t.name }

func (t *commandTab) hint() string {
	if t.scroll.limit > 0 {
		return "↑/↓ scroll · ctrl+r refresh · esc close"
	}
	return "ctrl+r refresh · esc close"
}

func (t *commandTab) run() tea.Cmd {
	t.closed()
	ctx, cancel := context.WithCancel(t.ctx)
	t.cancel = cancel
	t.gen++
	t.stale = false
	t.answers, t.waiting = make([]commandTabMsg, len(t.commands)), len(t.commands)
	cmds := make([]tea.Cmd, len(t.commands))
	for i, c := range t.commands {
		gen := t.gen
		cmds[i] = runCommandCmd(ctx, c.svc, c.name, "", func(result string, err error) tea.Msg {
			return commandTabMsg{from: t, gen: gen, i: i, result: result, err: err}
		})
	}
	return t.fetch.start(tea.Batch(cmds...))
}

func (t *commandTab) closed() {
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
}

func (t *commandTab) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tabShownMsg:
		if t.gen > 0 && !t.stale {
			return surfaceResult{}, nil
		}
		return surfaceResult{}, t.run()
	case tabInputElsewhereMsg:
		t.stale = true
	case commandTabMsg:
		if msg.from == t && msg.gen == t.gen {
			t.answers[msg.i] = msg
			if t.waiting--; t.waiting == 0 {
				t.fetch.pending = false
				t.closed()
			}
		}
	case spinner.TickMsg:
		return surfaceResult{}, t.fetch.tick(msg)
	case tea.KeyPressMsg:
		return t.key(msg)
	}
	return surfaceResult{}, nil
}

func (t *commandTab) key(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, commandTabKeys.close):
		return surfaceResult{close: true}, nil
	case key.Matches(msg, commandTabKeys.refresh):
		return surfaceResult{}, t.run()
	case key.Matches(msg, commandTabKeys.pageUp, commandTabKeys.pageDown):
		if t.scroll.limit == 0 {
			return surfaceResult{page: msg.String()}, nil
		}
		if key.Matches(msg, commandTabKeys.pageUp) {
			t.scroll.move(-t.rows)
		} else {
			t.scroll.move(t.rows)
		}
	case key.Matches(msg, commandTabKeys.up):
		t.scroll.move(-1)
	case key.Matches(msg, commandTabKeys.down):
		t.scroll.move(1)
	}
	return surfaceResult{}, nil
}

func (t *commandTab) mouse(msg tea.MouseMsg, _ int) (surfaceResult, tea.Cmd, bool) {
	wheel, ok := msg.(tea.MouseWheelMsg)
	if !ok || t.scroll.limit == 0 {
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

func (t *commandTab) body(width, height int) string {
	t.rows = height
	if t.fetch.loading() {
		return t.fetch.view()
	}
	var lines []string
	for i, a := range t.answers {
		text, style := sanitizePanelText(strings.TrimSpace(a.result)), lipgloss.NewStyle()
		if a.err != nil {
			text, style = "Error: "+sanitizePanelText(a.err.Error()), errorStyle
		}
		if i > 0 {
			lines = append(lines, "")
		}
		for line := range strings.SplitSeq(ansi.Wrap(text, max(width, 1), ""), "\n") {
			if line != "" {
				line = style.Render(line)
			}
			lines = append(lines, line)
		}
	}
	return t.scroll.window(strings.Join(lines, "\n"), height)
}
