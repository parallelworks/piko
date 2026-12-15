package tui

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/golden"
)

func introModel(t *testing.T, agent *stubAgent, seen func()) FSModel {
	t.Helper()
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Banner: Banner{Note: "piko"}, IntroducePiko: true, PikoIntroduced: seen})
	return sizedFS(t, m, 80, 24)
}

func pressKey(t *testing.T, m FSModel, text string) (FSModel, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(tea.KeyPressMsg{Code: rune(text[0]), Text: text})
	return next.(FSModel), cmd
}

func screenText(m FSModel) string {
	m.relayout()
	return ansi.Strip(m.View().Content)
}

// Each frame of the notice, as the box draws it at a fixed width, from the first cursor to the message's last line.
func TestGoldenPikoIntroFrames(t *testing.T) {
	for _, width := range []int{80, 30, 20} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			var b strings.Builder
			for i, f := range introFrames {
				fmt.Fprintf(&b, "frame %d, %q for %v\n", i, f.name, f.hold)
				for _, row := range introBox(f, width) {
					b.WriteString(ansi.Strip(row) + "\n")
				}
			}
			golden.RequireEqual(t, []byte(b.String()))
		})
	}
}

// The notice's final state over a window that just opened, at a wide and a narrow width.
func TestGoldenPikoIntro(t *testing.T) {
	for _, width := range []int{80, 34} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			m := sizedFS(t, introModel(t, &stubAgent{mode: "accept-edits"}, nil), width, 24)
			m, _ = pressKey(t, m, "x")
			snapshot(t, m)
		})
	}
}

func TestPikoIntroTakesAboutTwoSeconds(t *testing.T) {
	var total time.Duration
	for _, f := range introFrames[:len(introFrames)-1] {
		total += f.hold
	}
	if total < 1800*time.Millisecond || total > 2300*time.Millisecond {
		t.Errorf("the notice takes %v to settle, want about two seconds", total)
	}
	names := []string{}
	for _, f := range introFrames {
		if len(names) == 0 || names[len(names)-1] != f.name {
			names = append(names, f.name)
		}
	}
	want := []string{"", "p", "pw", "pw ", "pw c", "pw co", "pw cod", "pw code", "pw cod", "pw co", "pw c", "pw ", "pw", "p", "", "p", "pi", "pik", "piko"}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Errorf("the name is typed as %q, want %q", names, want)
	}
}

func TestPikoIntroPlaysEachFrameOnItsTick(t *testing.T) {
	m := introModel(t, &stubAgent{}, nil)
	if m.Init() == nil || m.intro.frame != 0 {
		t.Fatal("the window should start the notice at its first frame and schedule the next")
	}
	for i := 1; i < len(introFrames); i++ {
		next, cmd := m.Update(introTickMsg{gen: m.intro.gen, frame: i})
		m = next.(FSModel)
		if m.intro.frame != i {
			t.Fatalf("after tick %d the notice is at frame %d", i, m.intro.frame)
		}
		if last := i == len(introFrames)-1; (cmd == nil) != last {
			t.Fatalf("frame %d scheduled another tick: %v, want one unless it is the last", i, cmd != nil)
		}
	}
	if !m.ExitPikoIntroduced() {
		t.Error("a notice that played to its end should count as read")
	}
}

func TestPikoIntroFirstInputSkipsAndSecondDismisses(t *testing.T) {
	inputs := map[string]tea.Msg{
		"key":   tea.KeyPressMsg{Code: 'q', Text: "q"},
		"enter": tea.KeyPressMsg{Code: tea.KeyEnter},
		"click": tea.MouseClickMsg{Button: tea.MouseLeft, X: 40, Y: 12},
	}
	for name, input := range inputs {
		t.Run(name, func(t *testing.T) {
			seen := 0
			m := introModel(t, &stubAgent{}, func() { seen++ })
			stale := m.intro.gen
			if m.ExitPikoIntroduced() {
				t.Fatal("a notice still typing its name should not count as read")
			}

			next, cmd := m.Update(input)
			m = next.(FSModel)
			if !m.intro.settled() || m.intro.dismissed || !m.introShowing() {
				t.Fatalf("the first %s should show the final state and keep the notice open", name)
			}
			drainBatch(cmd)
			if seen > 0 {
				t.Fatal("skipping the animation remembered the notice as dismissed")
			}
			next, _ = m.Update(introTickMsg{gen: stale, frame: 3})
			if m = next.(FSModel); !m.intro.settled() {
				t.Fatal("a tick scheduled before the skip took the notice back to typing")
			}
			if !strings.Contains(screenText(m), "Your sessions, settings and skills carry over.") {
				t.Fatalf("the final state is not on screen:\n%s", screenText(m))
			}

			next, cmd = m.Update(input)
			m = next.(FSModel)
			if m.introShowing() || cmd == nil {
				t.Fatalf("the second %s should close the notice", name)
			}
			cmd()
			if seen != 1 {
				t.Errorf("dismissing remembered the notice %d times, want once", seen)
			}
			if strings.Contains(screenText(m), "pw code is now piko") {
				t.Error("the notice is still drawn after it was dismissed")
			}
			if m.composer.value() != "" {
				t.Errorf("a key meant for the notice reached the composer: %q", m.composer.value())
			}
			if !m.ExitPikoIntroduced() {
				t.Error("a dismissed notice should count as read")
			}
		})
	}
}

func TestPikoIntroUnderReduceMotionStartsSettled(t *testing.T) {
	m := introModel(t, &stubAgent{reduceMotion: true}, nil)
	if !m.intro.settled() || m.intro.tick() != nil {
		t.Fatal("with reduce motion on, the notice should show its final state at once and schedule nothing")
	}
	if !strings.Contains(screenText(m), "Start it with piko or pw piko; pw code still works.") {
		t.Errorf("the final state is not on screen:\n%s", screenText(m))
	}
	m, _ = pressKey(t, m, "x")
	if m.introShowing() {
		t.Error("with nothing to skip, the first key should close the notice")
	}
}

func TestPikoIntroLinksTheRepository(t *testing.T) {
	m := introModel(t, &stubAgent{reduceMotion: true}, nil)
	m.relayout()
	if view := m.View().Content; !strings.Contains(view, ansi.SetHyperlink(pikoRepository)+linkStyle.Render("github.com/parallelworks/piko")) {
		t.Errorf("the repository is not a link to %s", pikoRepository)
	}
}

func TestPikoIntroNeverShowsInAChildWindow(t *testing.T) {
	m := introModel(t, &stubAgent{reduceMotion: true}, nil)
	child := &agentSession{id: "task-1", name: "audit config", agent: &stubAgent{}, fromHistory: true}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)
	if m.introShowing() || strings.Contains(screenText(m), "pw code is now piko") {
		t.Fatal("the notice is drawn over a child's window")
	}
	m, _ = pressKey(t, m, "x")
	if m.intro.dismissed || m.composer.value() != "x" {
		t.Errorf("a key in a child's window went to the notice: dismissed=%v composer=%q", m.intro.dismissed, m.composer.value())
	}
}

func TestPikoIntroLeavesTheAnnouncementUnderTheBanner(t *testing.T) {
	m := introModel(t, &stubAgent{}, nil)
	next, _ := m.Update(AnnouncementMsg{From: "Acme Corp", Text: "New models are available."})
	m = next.(FSModel)
	header := ansi.Strip(strings.Join(headerLines(t, m, 80), "\n"))
	if !strings.Contains(header, "Message from Acme Corp:") || !strings.Contains(header, "New models are available.") {
		t.Errorf("the header lost the announcement: %q", header)
	}
	if !m.introShowing() {
		t.Error("the announcement closed the notice")
	}
}

func TestPikoIntroHidesTheTranscriptsImagesUnderIt(t *testing.T) {
	m := previewModel(t, graphicsKitty)
	m.intro = newPikoIntro(nil, true)
	if len(m.imagePlacements()) != 0 {
		t.Fatal("an image in the transcript is drawn over the notice")
	}
	m, _ = pressKey(t, m, "x")
	if len(m.imagePlacements()) != 1 {
		t.Error("the transcript's image did not come back once the notice closed")
	}
}

func TestWindowWithoutTheIntroShowsNone(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}, Banner: Banner{Note: "piko"}}), 80, 24)
	if m.introShowing() || m.ExitPikoIntroduced() || strings.Contains(screenText(m), "pw code is now piko") {
		t.Error("a window not asked to introduce piko showed the notice")
	}
}

// Every frame keeps a whole box inside the screen, its name on one line, however narrow the terminal.
func TestPikoIntroBoxStaysWholeAtEveryWidth(t *testing.T) {
	for width := 14; width <= 120; width++ {
		final := len(introBox(introFrames[len(introFrames)-1], width))
		for i, f := range introFrames {
			box := introBox(f, width)
			if len(box) > final {
				t.Fatalf("width %d, frame %d: the box is taller than its final state", width, i)
			}
			w := ansi.StringWidth(box[0])
			if w > width {
				t.Fatalf("width %d, frame %d: the box is %d columns wide", width, i, w)
			}
			for r, row := range box {
				plain := ansi.Strip(row)
				first, last := []rune(plain)[0], []rune(plain)[len([]rune(plain))-1]
				corner := r == 0 || r == len(box)-1
				if ansi.StringWidth(row) != w || (corner && !strings.ContainsRune("╭╰", first)) || (!corner && (first != '│' || last != '│')) {
					t.Fatalf("width %d, frame %d: row %d is broken: %q", width, i, r, plain)
				}
			}
			if !strings.Contains(ansi.Strip(box[1]), f.name) {
				t.Fatalf("width %d, frame %d: the name %q wrapped: %q", width, i, f.name, ansi.Strip(box[1]))
			}
		}
	}
}
