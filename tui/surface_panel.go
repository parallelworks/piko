package tui

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// tab is one page of a tabbedPanel, which draws its title on the strip, pads its body and draws its hint.
type tab interface {
	update(msg tea.Msg) (surfaceResult, tea.Cmd)
	body(width, height int) string
	title() string
	hint() string
}

// tabShownMsg tells a tab it is on screen, so it can fetch what it shows; refresh asks for a fresh read, as ctrl+r does.
type tabShownMsg struct{ refresh bool }

// tabHiddenMsg tells the shown tab another took its place.
type tabHiddenMsg struct{}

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
	strip  tabStrip
}

func (p *tabbedPanel) id() string { return p.name }

// shownTab is the tab a panel on screen shows.
func (p *tabbedPanel) shownTab() tab { return p.tabs[p.active] }

// showsCommandTab reports whether the surface on screen is a panel showing the command tab id names.
func showsCommandTab(owner surface, id uint64) bool {
	panel, ok := owner.(interface{ shownTab() tab })
	if !ok {
		return false
	}
	t, ok := panel.shownTab().(*commandTab)
	return ok && t.pollID == id
}

// show puts tab i on screen and returns the work it starts there.
func (p *tabbedPanel) show(i int) tea.Cmd {
	return p.showAs(i, tabShownMsg{})
}

func (p *tabbedPanel) showAs(i int, msg tabShownMsg) tea.Cmd {
	if p.active != i {
		p.tabs[p.active].update(tabHiddenMsg{})
	}
	p.active = i
	_, cmd := p.tabs[i].update(msg)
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
	if header := 2 + p.strip.rows; row >= header {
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
	// The strip starts under the panel's blank first row.
	if i, ok := p.strip.labelAt(row-1, click.Mouse().X); ok && click.Mouse().Button == tea.MouseLeft {
		return surfaceResult{}, p.show(i), true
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
	titles := make([]string, len(p.tabs))
	for i, tab := range p.tabs {
		titles[i] = tab.title()
	}
	strip := p.strip.draw(p.title, titles, p.active, width)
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

// tabStrip lays out a strip of tab labels and finds the one under a click.
type tabStrip struct {
	// From the last draw, which clicks measure against.
	rows   int
	labels []labelSpan
}

// labelSpan is where a label sits: its row in the strip and its columns.
type labelSpan struct{ row, from, to int }

// draw is the title, then the labels with the active one lit, a label that doesn't fit starting the next row whole, and the switch keys on the last row when they fit.
func (s *tabStrip) draw(title string, labels []string, active, width int) []string {
	rows := []string{""}
	used := 0
	if title != "" {
		rows[0], used = panelTitleStyle.Render(title), lipgloss.Width(title)
	}
	s.labels = s.labels[:0]
	for _, label := range tabLabels(labels, active) {
		gap, w := 1, lipgloss.Width(label)
		if used == 0 {
			gap = 0
		} else if used+gap+w > width {
			rows = append(rows, "")
			used, gap = 0, 0
		}
		rows[len(rows)-1] += strings.Repeat(" ", gap) + label
		s.labels = append(s.labels, labelSpan{row: len(rows) - 1, from: used + gap, to: used + gap + w})
		used += gap + w
	}
	hint := keyHint(keyLabel(panelKeys.next)+"/"+keyLabel(panelKeys.prev), "switch")
	if pad := width - used - lipgloss.Width(hint); len(labels) > 1 && pad > 0 {
		rows[len(rows)-1] += strings.Repeat(" ", pad) + hint
	}
	s.rows = len(rows)
	return rows
}

func (s *tabStrip) labelAt(row, x int) (int, bool) {
	for i, l := range s.labels {
		if l.row == row && x >= l.from && x < l.to {
			return i, true
		}
	}
	return 0, false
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
	// poll asks again quietly this long after the answers land while the tab shows, and sooner while one says it is refreshing.
	poll     time.Duration
	shown    bool
	polls    int // the poll whose tick may ask; showing the tab again starts a new one
	pending  []commandTabMsg
	answered time.Time
	tick     func(time.Duration, func(time.Time) tea.Msg) tea.Cmd
	pollID   uint64 // names the tab in its poll ticks, which would otherwise keep a closed tab alive until they fire
	// backoff counts the polls in a row an answer said it was refreshing, which spaces them out.
	backoff int
	wait    time.Duration // the last tick's, which a tick that found the panel covered waits again
}

// commandTabRefreshingPoll is how soon a tab first asks again after an answer says the daemon is reading it again;
// each further refreshing answer doubles it, up to commandTabRefreshingPollMax.
const (
	commandTabRefreshingPoll    = time.Second
	commandTabRefreshingPollMax = 8 * time.Second
)

var commandTabIDs atomic.Uint64

type commandTabPollMsg struct {
	tab   uint64
	polls int
	// covered is set when another surface or prompt hides the panel, so the tick waits instead of asking.
	covered bool
}

type tabCommand struct {
	svc  CommandService
	name string
	// refresh is the arguments ctrl+r sends, for a command that otherwise answers from a cache.
	refresh string
}

// commandTabMsg is one command's answer to a commandTab's run.
type commandTabMsg struct {
	from   *commandTab
	gen, i int
	answer serverapi.CommandResponse
	err    error
}

func newCommandTab(ctx context.Context, name string, commands ...tabCommand) *commandTab {
	return &commandTab{name: name, ctx: ctx, commands: commands, fetch: newListFetch("Loading…"), tick: tea.Tick, pollID: commandTabIDs.Add(1)}
}

func (t *commandTab) title() string { return t.name }

func (t *commandTab) hint() string {
	if t.scroll.limit > 0 {
		return "↑/↓ scroll · ctrl+r refresh · esc close"
	}
	return "ctrl+r refresh · esc close"
}

func (t *commandTab) run(refresh bool) tea.Cmd {
	return t.fetch.start(t.ask(refresh))
}

// ask keeps the answers in view until the new ones have all landed.
func (t *commandTab) ask(refresh bool) tea.Cmd {
	t.stop()
	ctx, cancel := context.WithCancel(t.ctx)
	t.cancel = cancel
	t.gen++
	t.polls++
	t.stale = false
	t.pending, t.waiting = make([]commandTabMsg, len(t.commands)), len(t.commands)
	cmds := make([]tea.Cmd, len(t.commands))
	for i, c := range t.commands {
		gen := t.gen
		args := ""
		if refresh {
			args = c.refresh
		}
		svc, name := c.svc, c.name
		cmds[i] = func() tea.Msg {
			msg := commandTabMsg{from: t, gen: gen, i: i}
			if noted, ok := svc.(noteCommandService); ok {
				msg.answer, msg.err = noted.SlashCommandAnswer(ctx, name, args)
			} else {
				msg.answer.Output, msg.err = svc.HandleSlashCommand(ctx, name, args)
			}
			return msg
		}
	}
	return tea.Batch(cmds...)
}

func (t *commandTab) schedule() tea.Cmd {
	// Only an answer from a cache the daemon keeps current changes without anything else asking.
	if t.poll <= 0 || !t.shown || t.waiting > 0 || !slices.ContainsFunc(t.answers, func(a commandTabMsg) bool { return a.answer.Cached }) {
		return nil
	}
	wait := t.poll
	if slices.ContainsFunc(t.answers, func(a commandTabMsg) bool { return a.answer.Refreshing }) {
		wait = min(commandTabRefreshingPoll<<min(t.backoff, 3), commandTabRefreshingPollMax)
		t.backoff++
	} else {
		t.backoff = 0
	}
	return t.tickAfter(wait)
}

func (t *commandTab) tickAfter(wait time.Duration) tea.Cmd {
	t.wait = wait
	t.polls++
	msg := commandTabPollMsg{tab: t.pollID, polls: t.polls}
	return t.tick(wait, func(time.Time) tea.Msg { return msg })
}

func (t *commandTab) stop() {
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
}

func (t *commandTab) closed() {
	t.stop()
	t.shown = false
}

func (t *commandTab) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tabShownMsg:
		t.shown = true
		if msg.refresh {
			return surfaceResult{}, t.run(true)
		}
		if t.gen > 0 && !t.stale {
			// Hidden past its interval, the tab would otherwise show an old answer for another whole one.
			if t.poll > 0 && t.waiting == 0 && time.Since(t.answered) >= t.poll {
				return surfaceResult{}, t.ask(false)
			}
			return surfaceResult{}, t.schedule()
		}
		return surfaceResult{}, t.run(false)
	case tabHiddenMsg:
		t.shown = false
	case tabInputElsewhereMsg:
		t.stale = true
	case commandTabPollMsg:
		if msg.tab == t.pollID && msg.polls == t.polls && t.shown {
			if msg.covered {
				return surfaceResult{}, t.tickAfter(t.wait)
			}
			return surfaceResult{}, t.ask(false)
		}
	case commandTabMsg:
		if msg.from == t && msg.gen == t.gen {
			t.pending[msg.i] = msg
			if t.waiting--; t.waiting == 0 {
				t.answers, t.pending, t.answered = t.pending, nil, time.Now()
				t.fetch.pending = false
				t.stop()
				return surfaceResult{}, t.schedule()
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
		return surfaceResult{}, t.run(true)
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
		text, style := sanitizePanelText(strings.TrimSpace(a.answer.Output)), lipgloss.NewStyle()
		note := ""
		if a.err != nil {
			text, style = "Error: "+sanitizePanelText(a.err.Error()), errorStyle
		} else if a.answer.Note != "" {
			note = sanitizePanelText(a.answer.Note) + "; ctrl+r to try again"
		}
		if i > 0 {
			lines = append(lines, "")
		}
		wrap := func(text string, style lipgloss.Style) {
			for line := range strings.SplitSeq(ansi.Wrap(text, max(width, 1), ""), "\n") {
				if line != "" {
					line = style.Render(line)
				}
				lines = append(lines, line)
			}
		}
		wrap(text, style)
		if note != "" {
			if text != "" {
				lines = append(lines, "")
			}
			wrap(note, dimStyle)
		}
	}
	return t.scroll.window(strings.Join(lines, "\n"), height)
}
