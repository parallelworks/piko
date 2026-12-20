package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

const pikoRepository = "https://github.com/parallelworks/piko"

// introLine is a line of the rename notice's message; gap puts a blank line above it.
type introLine struct {
	text, link string
	gap, dim   bool
}

var introMessage = []introLine{
	{text: "pw code is now piko, and it's going open source.", gap: true},
	{text: "github.com/parallelworks/piko", link: pikoRepository},
	{text: "Start it with piko or pw piko; pw code still works.", gap: true},
	{text: "Your sessions, settings and skills carry over."},
	{text: "press any key", gap: true, dim: true},
}

// introFrame is a step of the notice: the name as typed so far, and how many of the message's lines show under it.
type introFrame struct {
	name   string
	cursor bool
	lines  int
	// hold is how long the frame shows before the next; the last one stays.
	hold time.Duration
}

// introFrames type the name as pw code, take it back a letter at a time and type piko, then show the message a line at a time: about two seconds.
var introFrames = func() []introFrame {
	const was, now = "pw code", "piko"
	frames := []introFrame{{cursor: true, hold: 120 * time.Millisecond}}
	typed := func(name string, hold time.Duration) {
		frames = append(frames, introFrame{name: name, cursor: true, hold: hold})
	}
	for i := 1; i <= len(was); i++ {
		typed(was[:i], 60*time.Millisecond)
	}
	frames[len(frames)-1].hold = 320 * time.Millisecond
	for i := len(was) - 1; i >= 0; i-- {
		hold := 40 * time.Millisecond
		switch was[:i] {
		case "pw ":
			hold = 200 * time.Millisecond
		case "":
			hold = 120 * time.Millisecond
		}
		typed(was[:i], hold)
	}
	for i := 1; i <= len(now); i++ {
		typed(now[:i], 70*time.Millisecond)
	}
	frames[len(frames)-1].hold = 200 * time.Millisecond
	for n := 1; n <= len(introMessage); n++ {
		frames = append(frames, introFrame{name: now, lines: n, hold: 70 * time.Millisecond})
	}
	frames[len(frames)-1].hold = 0
	return frames
}()

// pikoIntro is the notice, shown once, that pw code is now piko.
type pikoIntro struct {
	frame     int
	gen       int // a skip voids the ticks already scheduled
	dismissed bool
	// seen remembers the notice was read, so it never shows again.
	seen func()
}

type introTickMsg struct{ gen, frame int }

func newPikoIntro(seen func(), reduceMotion bool) *pikoIntro {
	p := &pikoIntro{seen: seen}
	if reduceMotion {
		p.frame = len(introFrames) - 1
	}
	return p
}

func (p *pikoIntro) settled() bool { return p.frame == len(introFrames)-1 }

func (p *pikoIntro) tick() tea.Cmd {
	if p.settled() {
		return nil
	}
	gen, next := p.gen, p.frame+1
	return tea.Tick(introFrames[p.frame].hold, func(time.Time) tea.Msg { return introTickMsg{gen: gen, frame: next} })
}

// introShowing: the notice covers the main window until dismissed; a child's window never shows it.
func (m FSModel) introShowing() bool {
	return m.intro != nil && !m.intro.dismissed && m.active == 0
}

// advanceIntro finishes the typing at the first key or click, and closes the notice at the next.
func (m FSModel) advanceIntro() (tea.Model, tea.Cmd) {
	if !m.intro.settled() {
		m.intro.gen++
		m.intro.frame = len(introFrames) - 1
		return m, nil
	}
	m.intro.dismissed = true
	if seen := m.intro.seen; seen != nil {
		return m, func() tea.Msg {
			seen()
			return nil
		}
	}
	return m, nil
}

func (m FSModel) handleIntroTick(msg introTickMsg) (tea.Model, tea.Cmd) {
	if m.intro == nil || m.intro.dismissed || msg.gen != m.intro.gen {
		return m, nil
	}
	m.intro.frame = msg.frame
	return m, m.intro.tick()
}

// ExitPikoIntroduced reports that the notice reached its final state, so it was read.
func (m FSModel) ExitPikoIntroduced() bool { return m.intro != nil && m.intro.settled() }

// introTextWidth is the columns the message wraps at: its longest line, narrowed to the screen; the name and its cursor never wrap.
func introTextWidth(width int) int {
	natural := 0
	for _, l := range introMessage {
		natural = max(natural, ansi.StringWidth(l.text))
	}
	margin := 2
	if width < 24 {
		margin = 0
	}
	return max(min(natural, width-4-2*margin), len("pw code")+1)
}

func introRows(f introFrame, width int) []string {
	name := panelTitleStyle.Render(f.name)
	if f.cursor {
		name += accentStyle.Render("█")
	}
	rows := []string{name}
	for _, l := range introMessage[:f.lines] {
		if l.gap {
			rows = append(rows, "")
		}
		for part := range strings.SplitSeq(ansi.Wrap(l.text, width, "/"), "\n") {
			switch {
			case l.link != "":
				part = hyperlink(l.link, linkStyle.Render(part))
			case l.dim:
				part = dimStyle.Render(part)
			}
			rows = append(rows, part)
		}
	}
	return rows
}

func introBox(f introFrame, width int) []string {
	w := introTextWidth(width)
	return strings.Split(centerDialogStyle.Width(w+4).Render(strings.Join(introRows(f, w), "\n")), "\n")
}

// paintIntro lays the notice over the middle of the screen, its top where the finished box's is, so it grows downward.
func (m FSModel) paintIntro(lines []string) {
	box := introBox(introFrames[m.intro.frame], m.width)
	final := len(introRows(introFrames[len(introFrames)-1], introTextWidth(m.width))) + 2
	placeAt(lines, box, max((m.width-boxWidth(box))/2, 0), max((len(lines)-final)/2, 0))
}
