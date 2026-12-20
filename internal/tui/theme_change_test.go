package tui

import (
	"bytes"
	"fmt"
	"image/color"
	"os"
	"os/exec"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

const (
	// The muted colors mutedColor picks for the two palettes these tests switch between.
	darkMutedSGR  = "38;2;155;166;172" // #eeeeee on #1e3a4a
	lightMutedSGR = "38;2;102;102;102" // #000000 on #ffffff
)

// useTestColors applies terminal colors for one test and restores the startup state after it.
func useTestColors(t *testing.T, fg, bg string) {
	t.Helper()
	prevFg, prevBg, prevProfile, prevDark, prevMuted, prevBand := termFg, termBg, termProfile, mdDark, mutedFg, termBand
	t.Cleanup(func() {
		termFg, termBg, termProfile, mdDark, termBand = prevFg, prevBg, prevProfile, prevDark, prevBand
		setMutedColor(prevMuted)
		resetMarkdownRenderers()
	})
	termProfile = colorprofile.TrueColor
	useTerminalColors(lipgloss.Color(fg), lipgloss.Color(bg))
}

func TestUseTerminalColorsFollowsASwitch(t *testing.T) {
	useTestColors(t, "#eeeeee", "#1e3a4a")
	if !mdDark || !strings.Contains(dimStyle.Render("x"), darkMutedSGR) {
		t.Fatalf("dark palette: mdDark=%v, dim text %q", mdDark, dimStyle.Render("x"))
	}
	copied := dimStyle

	if !useTerminalColors(lipgloss.Color("#000000"), lipgloss.Color("#ffffff")) {
		t.Fatal("switching to a light palette reported no change")
	}
	if mdDark {
		t.Error("a white background still counts as dark")
	}
	if got := copied.Render("x"); !strings.Contains(got, lightMutedSGR) {
		t.Errorf("a style copied before the switch renders %q, want the light muted color", got)
	}
	if useTerminalColors(lipgloss.Color("#000000"), lipgloss.Color("#ffffff")) {
		t.Error("the same colors again reported a change")
	}
	if useTerminalColors(nil, lipgloss.Color("#ffffff")) || termFg == nil {
		t.Error("a background-only reply dropped the known foreground")
	}
}

func TestBandFollowsTheBackground(t *testing.T) {
	if got := bandSGR(); got != "\x1b[48;5;237m" {
		t.Fatalf("band with unknown colors = %q, want the fixed dark gray", got)
	}
	useTestColors(t, "#eeeeee", "#1e3a4a")
	got := bandSGR()
	var band color.RGBA
	if _, err := fmt.Sscanf(got, "\x1b[48;2;%d;%d;%dm", &band.R, &band.G, &band.B); err != nil {
		t.Fatalf("band = %q, want a color from the terminal's background", got)
	}
	band.A = 0xff
	if c := contrastRatio(band, termBg); c < bandContrast || c > 2 {
		t.Errorf("band %s is %.2f:1 against the background, want a step off it", hexColor(band), c)
	}
}

func TestThemeSwitchRestylesTheSession(t *testing.T) {
	useTestColors(t, "#eeeeee", "#1e3a4a")
	m := sizedFS(t, NewFullscreenModel(Config{
		Ctx: t.Context(), Agent: &stubAgent{},
		Banner: Banner{Version: "v7.0.0", Workspace: "/ws", Host: "cloud.parallel.works"},
	}), 80, 24)
	if view := m.View().Content; !strings.Contains(view, darkMutedSGR) {
		t.Fatalf("the dark palette's muted color is missing:\n%q", view)
	}
	thinking := &thinkingItem{raw: "weighing the options"}
	m.cur().items = append(m.cur().items, thinking)
	renderThinking(thinking, m.contentWidth())
	if !strings.Contains(thinking.rendered, darkMutedSGR) {
		t.Fatalf("thinking = %q, want the dark palette's muted color", thinking.rendered)
	}

	next, cmd := m.Update(uv.LightColorSchemeEvent{})
	if cmd == nil {
		t.Fatal("a light/dark report asked the terminal for nothing")
	}
	next, _ = next.(FSModel).Update(tea.ForegroundColorMsg{Color: lipgloss.Color("#000000")})
	next, _ = next.(FSModel).Update(tea.BackgroundColorMsg{Color: lipgloss.Color("#ffffff")})
	m = next.(FSModel)

	view := m.View().Content
	if strings.Contains(view, darkMutedSGR) {
		t.Errorf("text kept the dark palette's muted color after the switch:\n%q", view)
	}
	if line := rawLineWith(view, "v7.0.0"); !strings.Contains(line, lightMutedSGR) {
		t.Errorf("banner = %q, want its version in the light muted color", line)
	}
	if line := rawLineWith(view, "Type a message"); !strings.Contains(line, lightMutedSGR) {
		t.Errorf("composer placeholder = %q, want the light muted color", line)
	}
	if !strings.Contains(thinking.rendered, lightMutedSGR) {
		t.Errorf("thinking = %q, want it re-rendered in the light muted color", thinking.rendered)
	}
	if m.splash.bg == nil || !sameColor(m.splash.bg, lipgloss.Color("#ffffff")) {
		t.Errorf("splash background = %v, want the new white", m.splash.bg)
	}
}

func TestThemeSwitchDropsSurfaceRenders(t *testing.T) {
	useTestColors(t, "#eeeeee", "#1e3a4a")
	darkBand := bandSGR()
	m := goldenFS(t)
	p := openPreview(t, scrollableHistory(3))
	m.host.open(p)
	if !strings.Contains(strings.Join(p.preview.lines, "\n"), darkBand) {
		t.Fatalf("preview = %q, want its messages on the dark palette's band", p.preview.lines)
	}
	next, _ := m.Update(tea.ForegroundColorMsg{Color: lipgloss.Color("#000000")})
	next.(FSModel).Update(tea.BackgroundColorMsg{Color: lipgloss.Color("#ffffff")})
	if strings.Contains(strings.Join(p.preview.lines, "\n"), darkBand) {
		t.Error("the preview kept lines rendered in the previous colors")
	}
}

func TestExecProcessQuietsThemeReports(t *testing.T) {
	tty, err := os.CreateTemp(t.TempDir(), "tty")
	if err != nil {
		t.Fatal(err)
	}
	run := func() {
		t.Helper()
		c := &themeQuietCmd{Cmd: exec.CommandContext(t.Context(), "true")}
		c.SetStdin(&bytes.Buffer{})
		c.SetStdout(&bytes.Buffer{})
		c.SetStderr(&bytes.Buffer{})
		if err := c.Run(); err != nil {
			t.Fatal(err)
		}
	}
	stop := ReportThemeChanges(tty)
	run()
	stop()
	run() // reports are off now, so the command leaves the terminal alone
	got, err := os.ReadFile(tty.Name())
	if err != nil {
		t.Fatal(err)
	}
	on, off := ansi.SetModeLightDark, ansi.ResetModeLightDark
	if want := on + off + on + off; string(got) != want {
		t.Errorf("terminal got %q, want reports on, off for the command, back on, then off at exit", got)
	}
}

// A terminal can report a switch before its own colors change; the replies are asked for again until they match.
func TestThemeReportWaitsForItsColors(t *testing.T) {
	useTestColors(t, "#eeeeee", "#1e3a4a")
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}}), 80, 24)
	reply := func(fg, bg string) {
		t.Helper()
		next, _ := m.Update(tea.ForegroundColorMsg{Color: lipgloss.Color(fg)})
		next, _ = next.(FSModel).Update(tea.BackgroundColorMsg{Color: lipgloss.Color(bg)})
		m = next.(FSModel)
	}

	next, _ := m.Update(uv.LightColorSchemeEvent{})
	m = next.(FSModel)
	reply("#eeeeee", "#1e3a4a") // still the dark colors
	if !mdDark || m.themeWait.asks != 2 {
		t.Fatalf("after a stale reply: mdDark=%v, asks=%d; want dark kept and a second ask", mdDark, m.themeWait.asks)
	}
	if _, cmd := m.Update(askColorsMsg{}); cmd == nil {
		t.Fatal("the retry asked the terminal for nothing")
	}
	reply("#000000", "#ffffff")
	if mdDark || m.themeWait != (themeWait{}) {
		t.Fatalf("after the light reply: mdDark=%v, wait=%+v; want light and nothing waiting", mdDark, m.themeWait)
	}

	// A profile with the same colors in both modes never agrees, so the asks stop.
	next, _ = m.Update(uv.DarkColorSchemeEvent{})
	m = next.(FSModel)
	for range themeAsks {
		reply("#000000", "#ffffff")
	}
	if m.themeWait != (themeWait{}) || mdDark {
		t.Errorf("after %d unchanged replies: wait=%+v, mdDark=%v; want the wait dropped and the real colors kept", themeAsks, m.themeWait, mdDark)
	}
}

func TestMutedInkWithoutAColor(t *testing.T) {
	useTestColors(t, "#eeeeee", "#1e3a4a")
	copied := dimStyle
	setMutedColor(nil)
	if got := copied.Render("x"); !strings.Contains(got, "38;2;128;128;128") {
		t.Errorf("a copied style after the muted color is cleared = %q, want mid gray", got)
	}
}

// The 256-color palette's nearest entry to a bluish gray like One Dark's is teal, which the band must not take.
func TestBandStaysGrayOn256Colors(t *testing.T) {
	useTestColors(t, "#eeeeee", "#1e3a4a")
	termProfile = colorprofile.ANSI256
	useTerminalColors(lipgloss.Color("#abb2bf"), lipgloss.Color("#282c34"))
	got := bandSGR()
	var drawn color.Color
	var rgb color.RGBA
	var idx int
	if _, err := fmt.Sscanf(got, "\x1b[48;2;%d;%d;%dm", &rgb.R, &rgb.G, &rgb.B); err == nil {
		rgb.A = 0xff
		drawn = colorprofile.ANSI256.Convert(rgb)
	} else if _, err := fmt.Sscanf(got, "\x1b[48;5;%dm", &idx); err == nil {
		drawn = ansi.IndexedColor(idx)
	} else {
		t.Fatalf("band = %q, want a background color", got)
	}
	if r, g, b, _ := drawn.RGBA(); r != g || g != b {
		t.Errorf("a 256-color terminal draws the band on #282c34 in %s, want a gray", hexColor(drawn))
	}
}

func TestThemeSwitchRedrawsAViewedDiff(t *testing.T) {
	useTestColors(t, "#eeeeee", "#1e3a4a")
	addSGR := func(c color.Color) string {
		r, g, b, _ := c.RGBA()
		return fmt.Sprintf("48;2;%d;%d;%d", r>>8, g>>8, b>>8)
	}
	scheme := diffSchemes[defaultDiffScheme]
	darkAdd, lightAdd := addSGR(scheme.dark.add.bg), addSGR(scheme.light.add.bg)
	m := diffFS(t, testWorkspaceDiff())
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if view := m.View().Content; !strings.Contains(view, darkAdd) {
		t.Fatalf("the viewed diff lacks the dark palette's added-line background:\n%q", view)
	}
	next, _ := m.Update(tea.ForegroundColorMsg{Color: lipgloss.Color("#000000")})
	next, _ = next.(FSModel).Update(tea.BackgroundColorMsg{Color: lipgloss.Color("#ffffff")})
	if view := next.(FSModel).View().Content; strings.Contains(view, darkAdd) || !strings.Contains(view, lightAdd) {
		t.Errorf("after a switch to light, the viewed diff kept the dark palette:\n%q", view)
	}
}

// Commands run off the event loop, so under -race this fails if one reads a style a theme switch rewrites.
func TestCommandsReadNoStylesASwitchRewrites(t *testing.T) {
	useTestColors(t, "#eeeeee", "#1e3a4a")
	cmds := []tea.Cmd{
		openExistingSessions(&stubAgent{}),
		useClaudeAccountEverywhere(t.Context(), &movingAccountAgent{accountTestAgent: accountFixture()}, "work"),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, cmd := range cmds {
			cmd()
		}
	}()
	useTerminalColors(lipgloss.Color("#000000"), lipgloss.Color("#ffffff"))
	<-done
}

// A decided plan keeps its box's render by width, which a theme change doesn't move.
func TestThemeSwitchRedrawsADecidedPlan(t *testing.T) {
	useTestColors(t, "#eeeeee", "#1e3a4a")
	const darkCode, lightCode = "38;5;117", "38;5;31" // markdownStyle's inline code colors
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}}), 80, 24)
	m.cur().items = append(m.cur().items, &planItem{plan: "Run `go test` before the merge."})
	m.rebuild()
	if line := rawLineWith(m.View().Content, "go test"); !strings.Contains(line, darkCode) {
		t.Fatalf("plan = %q, want its code in the dark palette's color", line)
	}
	next, _ := m.Update(tea.ForegroundColorMsg{Color: lipgloss.Color("#000000")})
	next, _ = next.(FSModel).Update(tea.BackgroundColorMsg{Color: lipgloss.Color("#ffffff")})
	if line := rawLineWith(next.(FSModel).View().Content, "go test"); strings.Contains(line, darkCode) || !strings.Contains(line, lightCode) {
		t.Errorf("after a switch to light, plan = %q, want its code in the light palette's color", line)
	}
}

// A capped diff's "more lines" note is in the muted color, which changes without dark when one dark palette replaces another.
func TestThemeSwitchRedrawsACappedDiffsNote(t *testing.T) {
	useTestColors(t, "#eeeeee", "#1e3a4a")
	const blackMutedSGR = "38;2;153;153;153" // #ffffff on #000000
	item := &toolItem{name: "WriteFile", args: writeArgs(t, "notes.txt", strings.Repeat("line\n", maxWriteDiffLines+10))}
	note := func() string { return rawLineWith(strings.Join(item.render(80), "\n"), "more lines") }
	if line := note(); !strings.Contains(line, darkMutedSGR) {
		t.Fatalf("note = %q, want the first palette's muted color", line)
	}
	useTerminalColors(lipgloss.Color("#ffffff"), lipgloss.Color("#000000"))
	if line := note(); !mdDark || !strings.Contains(line, blackMutedSGR) {
		t.Errorf("after a switch to another dark palette, note = %q, want its muted color", line)
	}
}

// The agent center keeps its details pane's last message rendered by width, which a theme change doesn't move.
func TestThemeSwitchRedrawsAgentCenterDetails(t *testing.T) {
	useTestColors(t, "#eeeeee", "#1e3a4a")
	const darkCode, lightCode = "38;5;117", "38;5;31" // markdownStyle's inline code colors
	c := openCenter(&stubSessions{sessions: centerSessions(), histories: map[string][]HistoryItem{
		"a": {{Kind: "user", Text: "go"}, {Kind: "assistant", Text: "Run `go test` before the merge."}},
	}})
	if line := rawLineWith(c.view(140, 30), "go test"); !strings.Contains(line, darkCode) {
		t.Fatalf("details = %q, want the reply's code in the dark palette's color", line)
	}
	m := goldenFS(t)
	m.host.open(c)
	next, _ := m.Update(tea.ForegroundColorMsg{Color: lipgloss.Color("#000000")})
	next.(FSModel).Update(tea.BackgroundColorMsg{Color: lipgloss.Color("#ffffff")})
	if line := rawLineWith(c.view(140, 30), "go test"); strings.Contains(line, darkCode) || !strings.Contains(line, lightCode) {
		t.Errorf("after a switch to light, details = %q, want the reply's code in the light palette's color", line)
	}
}
