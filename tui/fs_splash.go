package tui

import (
	"image/color"
	"math"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// splashState is the faded logo behind a session that hasn't started; a click turns it to the code mark and back.
type splashState struct {
	start time.Time // zero unless a spin is playing
	from  float64   // the brightness a spin starts at, so a click mid-fade doesn't flicker
	now   time.Time // the latest tick, which View draws
	gen   int       // a new spin's ticks void the old one's
	still bool      // reduce motion: the marks swap in place instead of turning
	bg    color.Color
	faint bool // the color profile can't fade by blending, so a resting frame uses SGR faint

	renderer  splashRenderer
	cacheKey  splashKey
	cacheRows []string
}

type splashKey struct {
	cols, rows int
	pose       splashPose
	light      splashLight
	faint      bool
}

type splashTickMsg struct {
	gen int
	at  time.Time
}

// splashStage is where the logo draws, in screen cells.
type splashStage struct{ x, y, cols, rows int }

const (
	splashIdleOpacity   = 0.24
	splashTurnDuration  = 3000 * time.Millisecond
	splashTurnPause     = 650 * time.Millisecond
	splashSpinDuration  = 2*splashTurnDuration + splashTurnPause
	splashBrighten      = 220 * time.Millisecond
	splashHold          = 500 * time.Millisecond
	splashFade          = 900 * time.Millisecond
	splashSpinTotal     = splashSpinDuration + splashHold + splashFade
	splashFrameInterval = 33 * time.Millisecond
	splashMinRows       = 10
	splashMaxRows       = 22
)

func smootherstep(t float64) float64 {
	t = min(max(t, 0), 1)
	return t * t * t * (t*(t*6-15) + 10)
}

// splashTimeline turns the coin to the code mark and back, morphing while its back faces the viewer.
func splashTimeline(elapsed time.Duration, startOpacity float64, still bool) (pose splashPose, opacity float64) {
	leg, returning := elapsed, elapsed >= splashTurnDuration+splashTurnPause
	if returning {
		leg -= splashTurnDuration + splashTurnPause
	}
	p := min(leg.Seconds()/splashTurnDuration.Seconds(), 1)
	eased := smootherstep(p)
	if still {
		pose.blend = math.Round(eased)
	} else {
		pose.turn = eased * 2 * math.Pi
		pose.tilt = math.Sin(pose.turn) * 0.16 * (1 - p)
		pose.blend = smootherstep((eased - 0.35) / 0.45)
	}
	if returning {
		pose.blend = 1 - pose.blend
	}
	switch {
	case elapsed < splashBrighten:
		opacity = startOpacity + (1-startOpacity)*smootherstep(elapsed.Seconds()/splashBrighten.Seconds())
	case elapsed < splashSpinDuration+splashHold:
		opacity = 1
	default:
		fade := (elapsed - splashSpinDuration - splashHold).Seconds() / splashFade.Seconds()
		opacity = 1 - (1-splashIdleOpacity)*smootherstep(fade)
	}
	return pose, opacity
}

// splashStage centers the logo in the blank rows between the banner and the composer, or reports it doesn't fit.
func (m FSModel) splashStage() (splashStage, bool) {
	if m.splash == nil || m.active != 0 || m.host.owner() != nil || m.introShowing() || m.cur().phase() != phaseIdle ||
		m.composer.value() != "" || len(m.pendingImages) > 0 || m.composer.showShortcuts || m.transcript.searching || m.transcript.scrolledUp() ||
		len(m.cur().queued) > 0 || !onlyStartupItems(m.cur().items) {
		return splashStage{}, false
	}
	top := m.transcript.vp.TotalLineCount() - m.transcript.vp.YOffset() + 1
	bottom := m.transcript.vp.Height() - 1
	rows := min(bottom-top, splashMaxRows, (m.width-4)/2)
	if rows < splashMinRows {
		return splashStage{}, false
	}
	cols := rows * 2
	return splashStage{x: (m.width - cols) / 2, y: top + (bottom-top-rows)/2, cols: cols, rows: rows}, true
}

func onlyStartupItems(items []transcriptItem) bool {
	for _, it := range items {
		switch it.(type) {
		case *bannerItem, *noticeItem:
		default:
			return false
		}
	}
	return true
}

func (s *splashState) spinning() bool { return !s.start.IsZero() }

func (s *splashState) frame() (splashPose, float64) {
	if !s.spinning() {
		return splashPose{}, splashIdleOpacity
	}
	return splashTimeline(s.now.Sub(s.start), s.from, s.still)
}

func (s *splashState) tick() tea.Cmd {
	gen := s.gen
	return tea.Tick(splashFrameInterval, func(at time.Time) tea.Msg { return splashTickMsg{gen: gen, at: at} })
}

func (s *splashState) spin(now time.Time, reduceMotion bool) tea.Cmd {
	_, opacity := s.frame()
	s.gen++
	s.start, s.now, s.from, s.still = now, now, opacity, reduceMotion
	return s.tick()
}

// splashClick spins the logo when the click lands on it.
func (m FSModel) splashClick(x, y int) (tea.Cmd, bool) {
	st, ok := m.splashStage()
	if !ok || x < st.x || x >= st.x+st.cols || y < st.y || y >= st.y+st.rows {
		return nil, false
	}
	// A second click mid-spin would snap the pose; once it lands, another click replays it.
	if m.splash.spinning() && m.splash.now.Sub(m.splash.start) < splashSpinDuration {
		return nil, true
	}
	return m.splash.spin(time.Now(), m.reduceMotion), true
}

func (m FSModel) handleSplashTick(msg splashTickMsg) (tea.Model, tea.Cmd) {
	s := m.splash
	if msg.gen != s.gen || !s.spinning() {
		return m, nil
	}
	s.now = msg.at
	// Typing hides the logo mid-spin; it comes back at rest on the Parallel Works mark.
	if _, ok := m.splashStage(); !ok || s.now.Sub(s.start) >= splashSpinTotal {
		s.start = time.Time{}
		return m, nil
	}
	return m, s.tick()
}

// paint draws the logo over the blank viewport rows the stage covers.
func (s *splashState) paint(content string, st splashStage) string {
	lines := strings.Split(content, "\n")
	if st.y+st.rows > len(lines) {
		return content
	}
	pad := strings.Repeat(" ", st.x)
	for i, row := range s.render(st) {
		lines[st.y+i] = pad + row
	}
	return strings.Join(lines, "\n")
}

// render reuses the last frame when nothing moved, since hover and keystrokes repaint far more often than ticks.
func (s *splashState) render(st splashStage) []string {
	pose, opacity := s.frame()
	key := splashKey{cols: st.cols, rows: st.rows, pose: pose, light: newSplashLight(s.bg, opacity), faint: s.faint && opacity < 0.5}
	if key == s.cacheKey && s.cacheRows != nil {
		return s.cacheRows
	}
	cells := s.renderer.frame(st.cols, st.rows, pose, key.light)
	rows := make([]string, st.rows)
	for r := range rows {
		rows[r] = splashRow(cells[r*st.cols:(r+1)*st.cols], key.faint)
	}
	s.cacheKey, s.cacheRows = key, rows
	return rows
}

func splashRow(cells []splashCell, faint bool) string {
	var b strings.Builder
	var last [3]uint8
	open := false
	for _, c := range cells {
		if c.dots == 0 {
			if open {
				b.WriteString("\x1b[0m")
				open = false
			}
			b.WriteByte(' ')
			continue
		}
		if !open || c.rgb != last {
			b.WriteString("\x1b[")
			if faint {
				b.WriteString("2;")
			}
			b.WriteString("38;2;" + strconv.Itoa(int(c.rgb[0])) + ";" + strconv.Itoa(int(c.rgb[1])) + ";" + strconv.Itoa(int(c.rgb[2])) + "m")
			last, open = c.rgb, true
		}
		b.WriteRune(rune(0x2800 + int(c.dots)))
	}
	if open {
		b.WriteString("\x1b[0m")
	}
	return b.String()
}
