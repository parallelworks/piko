package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
)

func splashFS(t *testing.T, agent *stubAgent) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Banner: "pw code"})
	return sizedFS(t, m, 80, 32)
}

func hasBraille(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r > 0x2800 && r <= 0x28FF })
}

func clickSplash(t *testing.T, m FSModel) (FSModel, tea.Cmd) {
	t.Helper()
	st, ok := m.splashStage()
	if !ok {
		t.Fatal("the logo should show at an empty prompt")
	}
	next, cmd := m.Update(tea.MouseClickMsg{X: st.x + st.cols/2, Y: st.y + st.rows/2, Button: tea.MouseLeft})
	return next.(FSModel), cmd
}

// The logo fills the blank rows under the banner while the session waits for its first prompt.
func TestGoldenSplash(t *testing.T) {
	snapshot(t, splashFS(t, &stubAgent{mode: "accept-edits"}))
}

func TestSplashHidesOnceTheSessionIsUnderway(t *testing.T) {
	for name, act := range map[string]func(t *testing.T, m FSModel) FSModel{
		"typing": func(t *testing.T, m FSModel) FSModel {
			next, _ := m.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
			return next.(FSModel)
		},
		"a conversation": func(t *testing.T, m FSModel) FSModel {
			m.cur().items = append(m.cur().items, &userItem{text: "add error handling"})
			m.rebuild()
			return m
		},
		"a short terminal": func(t *testing.T, m FSModel) FSModel {
			return sizedFS(t, m, 80, 14)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := splashFS(t, &stubAgent{mode: "accept-edits"})
			if !hasBraille(m.View().Content) {
				t.Fatal("the logo should show at an empty prompt")
			}
			m = act(t, m)
			m.relayout()
			if hasBraille(m.View().Content) {
				t.Error("the logo should be gone")
			}
		})
	}
}

func TestSplashClickTurnsToTheCodeMarkAndBack(t *testing.T) {
	m := splashFS(t, &stubAgent{mode: "accept-edits", mouseClicks: true})
	resting := m.View().Content
	m, cmd := clickSplash(t, m)
	if cmd == nil || !m.splash.spinning() {
		t.Fatal("a click on the logo should start a spin")
	}
	start, gen := m.splash.start, m.splash.gen
	at := func(d time.Duration) (splashPose, string) {
		t.Helper()
		next, _ := m.Update(splashTickMsg{gen: gen, at: start.Add(d)})
		m = next.(FSModel)
		pose, _ := m.splash.frame()
		return pose, m.View().Content
	}

	if _, view := at(splashTurnDuration / 4); view == resting {
		t.Error("a frame mid-turn should differ from the resting logo")
	}
	if pose, _ := at(splashTurnDuration + splashTurnPause/2); pose.blend != 1 {
		t.Errorf("blend = %v between the turns, want the code mark", pose.blend)
	}
	if pose, _ := at(splashSpinDuration); pose.blend != 0 {
		t.Errorf("blend = %v once the second turn lands, want the Parallel Works mark", pose.blend)
	}
	if _, view := at(splashSpinTotal); m.splash.spinning() || view != resting {
		t.Error("the spin should end at rest on the Parallel Works mark")
	}
}

func TestSplashIgnoresStaleTicks(t *testing.T) {
	m := splashFS(t, &stubAgent{mode: "accept-edits", mouseClicks: true})
	m, _ = clickSplash(t, m)
	next, _ := m.Update(splashTickMsg{gen: m.splash.gen - 1, at: m.splash.start.Add(splashSpinTotal)})
	if !next.(FSModel).splash.spinning() {
		t.Error("an older spin's tick should not end the current one")
	}
}

func TestSplashTypingMidSpinStopsIt(t *testing.T) {
	m := splashFS(t, &stubAgent{mode: "accept-edits", mouseClicks: true})
	m, _ = clickSplash(t, m)
	next, _ := m.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	m = next.(FSModel)
	next, cmd := m.Update(splashTickMsg{gen: m.splash.gen, at: m.splash.start.Add(splashFrameInterval)})
	m = next.(FSModel)
	if m.splash.spinning() || cmd != nil {
		t.Error("a hidden logo should stop ticking")
	}
}

func TestSplashClickUnderReduceMotionSwapsInPlace(t *testing.T) {
	m := splashFS(t, &stubAgent{mode: "accept-edits", mouseClicks: true, reduceMotion: true})
	m, _ = clickSplash(t, m)
	for _, tc := range []struct {
		at    time.Duration
		blend float64
	}{
		{splashTurnDuration / 4, 0},
		{splashTurnDuration + splashTurnPause/2, 1},
		{splashSpinDuration, 0},
	} {
		next, _ := m.Update(splashTickMsg{gen: m.splash.gen, at: m.splash.start.Add(tc.at)})
		m = next.(FSModel)
		if pose, _ := m.splash.frame(); pose != (splashPose{blend: tc.blend}) {
			t.Errorf("pose at %v = %+v, want blend %v without turning", tc.at, pose, tc.blend)
		}
	}
}

func TestSplashClickMisses(t *testing.T) {
	for name, tc := range map[string]struct {
		clicks bool
		x      func(splashStage) int
	}{
		"beside the logo": {clicks: true, x: func(st splashStage) int { return st.x - 1 }},
		"clicks off":      {clicks: false, x: func(st splashStage) int { return st.x + st.cols/2 }},
	} {
		t.Run(name, func(t *testing.T) {
			m := splashFS(t, &stubAgent{mode: "accept-edits", mouseClicks: tc.clicks})
			st, _ := m.splashStage()
			next, _ := m.Update(tea.MouseClickMsg{X: tc.x(st), Y: st.y + st.rows/2, Button: tea.MouseLeft})
			if next.(FSModel).splash.spinning() {
				t.Error("the logo should not spin")
			}
		})
	}
}

// Without 256 colors a blend toward the background lands on a bright palette entry, so the resting logo goes faint instead.
func TestSplashFaintWithoutColorDepth(t *testing.T) {
	m := splashFS(t, &stubAgent{mode: "accept-edits"})
	if strings.Contains(m.View().Content, "\x1b[2;38") {
		t.Fatal("a truecolor terminal fades the logo by color alone")
	}
	next, _ := m.Update(tea.ColorProfileMsg{Profile: colorprofile.ANSI})
	m = next.(FSModel)
	if !strings.Contains(m.View().Content, "\x1b[2;38") {
		t.Error("a 16-color terminal should draw the resting logo faint")
	}
	if !hasBraille(ansi.Strip(m.View().Content)) {
		t.Error("the logo should still show")
	}
}
