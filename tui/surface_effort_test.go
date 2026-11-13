package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestEffortSliderLevels(t *testing.T) {
	var got []string
	for _, l := range EffortSliderLevels() {
		got = append(got, l.Value)
	}
	if !slices.Equal(got, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Errorf("levels = %v", got)
	}
}

func TestEffortIndex(t *testing.T) {
	levels := EffortSliderLevels()
	for value, want := range map[string]int{
		"low": 0, "high": 2, "max": 4,
		// What an older daemon may still report.
		"": 2, "none": 0, "minimal": 0, "turbo": 2,
	} {
		if got := effortIndex(value, levels); got != want {
			t.Errorf("effortIndex(%q) = %d, want %d", value, got, want)
		}
	}
}

func TestStepEffort(t *testing.T) {
	// The stops don't follow the model: one it lacks is still a stop, and the model runs it as its nearest.
	svc := &stubModels{effort: "high", supported: []string{"low", "medium", "high"}}
	for _, tc := range []struct {
		delta   int
		want    string
		changed bool
	}{
		{1, "xhigh", true},
		{1, "max", true},
		{1, "max", false},
		{-1, "xhigh", true},
		{-1, "high", true},
		{-1, "medium", true},
		{-1, "low", true},
		{-1, "low", false},
	} {
		level, changed := stepEffort(svc, tc.delta)
		if level.Value != tc.want || changed != tc.changed || svc.effort != tc.want {
			t.Fatalf("step %+d: got (%q, %v) with effort %q, want (%q, %v)", tc.delta, level.Value, changed, svc.effort, tc.want, tc.changed)
		}
		if changed && svc.savedEffort != tc.want {
			t.Errorf("step %+d: saved %q, want %q", tc.delta, svc.savedEffort, tc.want)
		}
	}

	// An older daemon's level sits on the stop it runs as without being it, so stepping onto that stop still saves.
	svc = &stubModels{effort: "none"}
	if level, moved := stepEffort(svc, -1); level.Value != "low" || !moved || svc.effort != "low" {
		t.Errorf("down from none = (%q, %v) with effort %q, want low saved", level.Value, moved, svc.effort)
	}
}

func TestEffortSliderRowsMarkerTracksSelection(t *testing.T) {
	levels := EffortSliderLevels()
	for cursor := range levels {
		rows := effortSliderRows(cursor, levels)
		header, rule, labels := ansi.Strip(rows[0]), []rune(ansi.Strip(rows[1])), ansi.Strip(rows[2])
		if !strings.HasPrefix(header, "Faster") || !strings.HasSuffix(header, "Smarter") {
			t.Errorf("header = %q, want Faster…Smarter", header)
		}
		start, end := wordSpan(labels, cursor)
		if got := labels[start:end]; got != levels[cursor].Label {
			t.Fatalf("cursor %d: label %d of %q is %q, want %q", cursor, cursor, labels, got, levels[cursor].Label)
		}
		if marker := slices.Index(rule, '▲'); marker < start || marker >= end {
			t.Errorf("cursor %d: marker at col %d, label %q spans [%d,%d)", cursor, marker, levels[cursor].Label, start, end)
		}
	}
}

// wordSpan is where the n-th space-separated word of an ASCII row starts and ends.
func wordSpan(row string, n int) (start, end int) {
	for range n + 1 {
		start = end + strings.IndexFunc(row[end:], func(r rune) bool { return r != ' ' })
		end = start + strings.IndexByte(row[start:]+" ", ' ')
	}
	return start, end
}

func TestEffortMaxChip(t *testing.T) {
	levels := EffortSliderLevels()
	maxStop := len(levels) - 1

	chipRows := effortSliderRows(maxStop, levels)
	plainRows := effortSliderRows(0, levels)
	if ansi.Strip(chipRows[2]) != ansi.Strip(plainRows[2]) {
		t.Fatal("the chip must restyle the max label without changing the row text")
	}
	// The chip is the only slider style with a background color (SGR 48).
	if !strings.Contains(chipRows[2], "48;") {
		t.Error("highlighting max must render its label as an inverse chip")
	}
	if strings.Contains(plainRows[2], "48;") {
		t.Error("other stops must not render chip backgrounds")
	}
}

// peerEffort changes level after every read, as a peer's update can between two.
type peerEffort struct {
	stubModels
	reads []string
}

func (p *peerEffort) Effort() string {
	level := p.reads[0]
	p.reads = p.reads[1:]
	return level
}

func pressEffort(e *effortSurface, keys ...rune) surfaceResult {
	var res surfaceResult
	for _, k := range keys {
		res, _ = e.update(tea.KeyPressMsg{Code: k})
	}
	return res
}

func effortView(e *effortSurface) string {
	return e.view(120, surfaceHost{}.budget(30))
}

func TestEffortCloudFillsPanel(t *testing.T) {
	cloudBlocks := func(view string) int {
		return strings.Count(ansi.Strip(view), "▀")
	}
	levels := EffortSliderLevels()
	onMax := func(phase int) string {
		return effortView(&effortSurface{levels: levels, cursor: len(levels) - 1, wavePhase: phase})
	}

	view := onMax(effortBurstTicks + 2)
	if cloudBlocks(view) == 0 {
		t.Fatal("max view must fill the panel body with cloud blocks")
	}
	for _, l := range levels {
		if !strings.Contains(ansi.Strip(view), l.Label) {
			t.Fatalf("slider label %q lost under the cloud", l.Label)
		}
	}
	if onMax(effortBurstTicks+5) == view {
		t.Error("settled phases rendered identically; the cloud does not drift")
	}
	// The landing bloom starts small.
	if cloudBlocks(onMax(2)) >= cloudBlocks(view) {
		t.Error("the bloom must reveal the wash progressively")
	}
	if cloudBlocks(effortView(&effortSurface{levels: levels, wavePhase: effortBurstTicks + 2})) != 0 {
		t.Error("cloud must only render while max is highlighted")
	}
}

func TestEffortWaveLoop(t *testing.T) {
	e := newEffortSurface(&stubModels{effort: "max"}, false)
	if !effortMaxSelected(e.cursor, e.levels) {
		t.Fatal("cursor should open on the max stop")
	}
	if e.armWave() == nil {
		t.Fatal("opening the slider on max must arm the wave tick")
	}

	if _, cmd := e.update(effortWaveMsg{from: e, gen: e.waveGen}); e.wavePhase != 1 || cmd == nil {
		t.Fatalf("a live tick must advance the phase and re-arm, got phase %d", e.wavePhase)
	}
	if _, cmd := e.update(effortWaveMsg{from: e, gen: e.waveGen - 1}); e.wavePhase != 1 || cmd != nil {
		t.Fatalf("a stale-generation tick must die, got phase %d", e.wavePhase)
	}

	// Moving off max lets the loop die at its next tick.
	pressEffort(e, tea.KeyLeft)
	if _, cmd := e.update(effortWaveMsg{from: e, gen: e.waveGen}); cmd != nil {
		t.Fatal("the wave must stop once max is no longer highlighted")
	}
}

// A reopened slider counts generations from zero again, so the last one's tick must not drive it.
func TestEffortWaveIgnoresAnEarlierSlidersTick(t *testing.T) {
	svc := &stubModels{effort: "max"}
	closed := newEffortSurface(svc, false)
	closed.armWave()
	reopened := newEffortSurface(svc, false)
	reopened.armWave()

	if _, cmd := reopened.update(effortWaveMsg{from: closed, gen: closed.waveGen}); reopened.wavePhase != 0 || cmd != nil {
		t.Fatalf("the closed slider's tick moved the open one to phase %d", reopened.wavePhase)
	}
}

func TestEffortWaveReduceMotion(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", effort: "max", reduceMotion: true}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)

	_, cmd := m.submitMessage("/effort")
	if cmd != nil {
		t.Fatal("reduce-motion must not arm the wave tick")
	}
}

func TestEffortSliderOpenAdjustConfirm(t *testing.T) {
	svc := &stubModels{effort: "medium", supported: []string{"low", "medium", "high"}}
	e := newEffortSurface(svc, false)
	if len(e.levels) != 5 {
		t.Fatalf("levels = %d, want pw code's five whatever the model takes", len(e.levels))
	}
	if e.cursor != 1 {
		t.Fatalf("cursor = %d, want 1 (the current level, medium)", e.cursor)
	}

	view := ansi.Strip(effortView(e))
	if !strings.Contains(view, "Effort") || !strings.Contains(view, "←/→ to adjust") {
		t.Error("effort panel missing title or hint")
	}
	if !strings.Contains(view, "xhigh") {
		t.Error("slider must offer a level the model lacks, which it runs as its nearest")
	}

	pressEffort(e, tea.KeyRight, tea.KeyRight, tea.KeyRight, tea.KeyRight)
	if e.cursor != 4 {
		t.Fatalf("cursor = %d, want 4 (clamped at the last stop)", e.cursor)
	}

	res := pressEffort(e, tea.KeyEnter)
	if _, ok := res.intent.(effortPickedMsg); !res.close || !ok {
		t.Fatalf("enter left %+v, want the slider closed on its pick", res)
	}
	if svc.effort != "max" || svc.savedEffort != "max" {
		t.Errorf("effort %q, saved %q; want both max", svc.effort, svc.savedEffort)
	}
}

// A change mid-open can't move the cursor off the level the slider opened on.
func TestEffortSliderReadsTheLevelOnce(t *testing.T) {
	svc := &peerEffort{supported: []string{"low", "medium", "high"}, reads: []string{"xhigh", "max"}}
	e := newEffortSurface(svc, false)
	if got := e.levels[e.cursor].Value; got != "xhigh" {
		t.Fatalf("slider opened on %q, want xhigh", got)
	}
}

func TestEffortSliderEscCancels(t *testing.T) {
	svc := &stubModels{effort: "low"}
	res := pressEffort(newEffortSurface(svc, false), tea.KeyLeft, tea.KeyEscape)
	if !res.close || res.intent != nil {
		t.Fatalf("esc left %+v, want the slider closed with nothing to apply", res)
	}
	if svc.effort != "low" || svc.savedEffort != "" {
		t.Errorf("effort %q, saved %q; esc must change and persist nothing", svc.effort, svc.savedEffort)
	}
}

// Confirming runs what queued behind the slider, and the transcript follows it.
func TestFSEffortConfirmHandsInputBack(t *testing.T) {
	m := submitFS(t, goldenFS(t), "/effort")
	requireSurface[*effortSurface](t, m)
	m.cur().queued = []string{"!echo hi"}
	m.transcript.follow = false

	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.host.owner() != nil || !m.transcript.follow {
		t.Fatalf("owner %T, follow %v; want the slider gone and the transcript following", m.host.owner(), m.transcript.follow)
	}
	requirePhase(t, m, phaseShell)
}

func TestStatusLineShowsEffort(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", effort: "high"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)

	if line := ansi.Strip(m.statusLine()); !strings.Contains(line, "me:test/model high") {
		t.Errorf("status line missing effort beside the model, got: %s", line)
	}

	// The gateway may apply a translated level; the line shows the effective one.
	agent.appliedEffort = "low"
	if line := ansi.Strip(m.statusLine()); !strings.Contains(line, "me:test/model low") {
		t.Errorf("status line must show the applied level, got: %s", line)
	}

	agent.appliedEffort = ""
	agent.effortInactive = true
	if line := ansi.Strip(m.statusLine()); !strings.Contains(line, "me:test/model high (dropped)") {
		t.Errorf("status line must mark a dropped effort, got: %s", line)
	}

	agent.effortInactive = false
	agent.effort = ""
	if line := ansi.Strip(m.statusLine()); strings.Contains(line, "high") {
		t.Errorf("default effort must stay off the status line, got: %s", line)
	}
}

func TestEffortWashCoversStatusLine(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", effort: "max"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = submitFS(t, sizedFS(t, m, 100, 30), "/effort")
	requireSurface[*effortSurface](t, m).wavePhase = effortBurstTicks + 5

	footer, _ := m.footerView()
	lines := strings.Split(strings.TrimRight(footer, "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(ansi.Strip(last), "me:test/model max") {
		t.Fatalf("status content lost under the wash, got: %q", ansi.Strip(last))
	}
	if !strings.Contains(last, "▀") {
		t.Error("the settled wash must cover the status line row")
	}
}

func TestEffortInlineArgBypassesSlider(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = submitFS(t, sizedFS(t, m, 100, 30), "/effort high")
	if m.host.owner() != nil {
		t.Fatalf("/effort with an argument must not open the slider, got %T", m.host.owner())
	}
}

// The max stop's curtain washes the footer's margin too, as it does the status line under it.
func TestEffortMaxCurtainDrawsEdgeToEdge(t *testing.T) {
	e := newEffortSurface(&stubModels{effort: "max"}, false)
	lines := strings.Split(framedView(e, 80, 12), "\n")
	for i, line := range lines[1:] {
		if w := ansi.StringWidth(line); w != 80 {
			t.Errorf("row %d under the rule is %d wide, want the curtain across all 80 columns", i, w)
		}
	}
	pressEffort(e, tea.KeyLeft)
	if title := ansi.Strip(strings.Split(framedView(e, 80, 12), "\n")[2]); !strings.HasPrefix(title, strings.Repeat(" ", panelMargin)+"Effort") {
		t.Errorf("below max the title row is %q, want it inset by the margin", title)
	}
}

func TestEffortSliderHoldsStillMovingOntoMax(t *testing.T) {
	for _, width := range []int{36, 80} {
		e := newEffortSurface(&stubModels{effort: "max"}, false)
		fasterAt := func() int {
			for line := range strings.SplitSeq(ansi.Strip(framedView(e, width, 12)), "\n") {
				if i := strings.Index(line, "Faster"); i >= 0 {
					return i
				}
			}
			return -1
		}
		atMax := fasterAt()
		pressEffort(e, tea.KeyLeft)
		if below := fasterAt(); below < 0 || below != atMax {
			t.Errorf("at %d columns the slider starts at column %d on max and %d below it, want it to hold still", width, atMax, below)
		}
	}
}
