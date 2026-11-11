package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestEffortSliderLevels(t *testing.T) {
	values := func(levels []EffortLevel) []string {
		out := make([]string, len(levels))
		for i, l := range levels {
			out[i] = l.Value
		}
		return out
	}

	// No capability data: default plus the full vocabulary.
	if got := values(EffortSliderLevels(nil)); !slices.Equal(got, []string{"", "none", "minimal", "low", "medium", "high", "xhigh", "max"}) {
		t.Errorf("unknown model levels = %v", got)
	}

	// Catalog-known model: default plus exactly its set, in vocabulary order.
	if got := values(EffortSliderLevels([]string{"high", "low", "medium"})); !slices.Equal(got, []string{"", "low", "medium", "high"}) {
		t.Errorf("catalog levels = %v", got)
	}

	// A model that rejects effort entirely reports only "none".
	if got := values(EffortSliderLevels([]string{"none"})); !slices.Equal(got, []string{"", "none"}) {
		t.Errorf("effortless model levels = %v", got)
	}
}

func TestEffortLevelsForInsertsActiveLevel(t *testing.T) {
	values := func(levels []EffortLevel) []string {
		out := make([]string, len(levels))
		for i, l := range levels {
			out[i] = l.Value
		}
		return out
	}

	// An active level the model's set doesn't offer is inserted in vocabulary order.
	if got := values(effortLevelsFor("minimal", []string{"low", "medium", "high"})); !slices.Equal(got, []string{"", "minimal", "low", "medium", "high"}) {
		t.Errorf("levels = %v", got)
	}
	if got := values(effortLevelsFor("max", []string{"low", "medium"})); !slices.Equal(got, []string{"", "low", "medium", "max"}) {
		t.Errorf("levels = %v", got)
	}

	// A supported or default active level leaves the stops untouched.
	if got := values(effortLevelsFor("high", []string{"low", "high"})); !slices.Equal(got, []string{"", "low", "high"}) {
		t.Errorf("levels = %v", got)
	}
	if got := values(effortLevelsFor("", []string{"low"})); !slices.Equal(got, []string{"", "low"}) {
		t.Errorf("levels = %v", got)
	}
}

func TestEffortIndex(t *testing.T) {
	full := EffortSliderLevels(nil)
	if got := effortIndex("high", full); got != 5 {
		t.Errorf("effortIndex(high) = %d, want 5", got)
	}
	if got := effortIndex("", full); got != 0 {
		t.Errorf("effortIndex(default) = %d, want 0", got)
	}
	// A level the model's slider doesn't offer lands on the default stop, not out of range.
	narrow := EffortSliderLevels([]string{"low", "medium"})
	if got := effortIndex("xhigh", narrow); got != 0 {
		t.Errorf("effortIndex(xhigh, narrow) = %d, want 0", got)
	}
}

func TestStepEffort(t *testing.T) {
	svc := &stubModels{effort: "low", supported: []string{"low", "medium", "high"}}
	for _, tc := range []struct {
		delta   int
		want    string
		changed bool
	}{
		{1, "medium", true},
		{1, "high", true},
		{1, "high", false},
		{-1, "medium", true},
		{-1, "low", true},
		{-1, "", true},
		{-1, "", false},
	} {
		level, changed := stepEffort(svc, tc.delta)
		if level.Value != tc.want || changed != tc.changed || svc.effort != tc.want {
			t.Fatalf("step %+d: got (%q, %v) with effort %q, want (%q, %v)", tc.delta, level.Value, changed, svc.effort, tc.want, tc.changed)
		}
		if changed && svc.savedEffort != tc.want {
			t.Errorf("step %+d: saved %q, want %q", tc.delta, svc.savedEffort, tc.want)
		}
	}

	// A level the model doesn't offer is a stop until stepped off, as on the slider.
	svc = &stubModels{effort: "max", supported: []string{"low", "medium"}}
	if level, _ := stepEffort(svc, -1); level.Value != "medium" {
		t.Errorf("down from an unoffered max = %q, want medium", level.Value)
	}
	if level, changed := stepEffort(svc, 1); level.Value != "medium" || changed {
		t.Errorf("up from medium once max is left = (%q, %v), want medium unchanged", level.Value, changed)
	}

	// A level outside the vocabulary sits on the default stop without being it, so either key moves off it.
	for delta, want := range map[int]string{-1: "", 1: "low"} {
		svc = &stubModels{effort: "turbo", supported: []string{"low", "medium"}}
		if level, moved := stepEffort(svc, delta); level.Value != want || !moved || svc.effort != want {
			t.Errorf("step %+d from an unknown level = (%q, %v) with effort %q, want %q", delta, level.Value, moved, svc.effort, want)
		}
	}
}

func TestEffortSliderRowsMarkerTracksSelection(t *testing.T) {
	levels := EffortSliderLevels(nil)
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
	levels := EffortSliderLevels(nil)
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
	levels := EffortSliderLevels(nil)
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
	// Stops are the model's set: default, low, medium, high.
	if len(e.levels) != 4 {
		t.Fatalf("levels = %d, want 4 (default + the model's set)", len(e.levels))
	}
	if e.cursor != 2 {
		t.Fatalf("cursor = %d, want 2 (the current level, medium)", e.cursor)
	}

	view := ansi.Strip(effortView(e))
	if !strings.Contains(view, "Effort") || !strings.Contains(view, "←/→ to adjust") {
		t.Error("effort panel missing title or hint")
	}
	if strings.Contains(view, "xhigh") {
		t.Error("slider must not offer levels the model does not support")
	}

	pressEffort(e, tea.KeyRight, tea.KeyRight)
	if e.cursor != 3 {
		t.Fatalf("cursor = %d, want 3 (clamped at the last stop)", e.cursor)
	}

	res := pressEffort(e, tea.KeyEnter)
	if n, _ := res.intent.(settingMsg); !res.close || n.text != "Effort set to high" {
		t.Fatalf("enter left %+v, want the slider closed on a notice of the new level", res)
	}
	if svc.effort != "high" || svc.savedEffort != "high" {
		t.Errorf("effort %q, saved %q; want both high", svc.effort, svc.savedEffort)
	}
}

func TestEffortSliderRepresentsUnsupportedActiveLevel(t *testing.T) {
	svc := &stubModels{effort: "xhigh", supported: []string{"low", "medium", "high"}}
	e := newEffortSurface(svc, false)
	if len(e.levels) != 5 {
		t.Fatalf("levels = %d, want 5 (the model's set plus the active level)", len(e.levels))
	}
	if e.cursor != 4 || e.levels[4].Value != "xhigh" {
		t.Fatalf("cursor = %d on %q, want the active level highlighted", e.cursor, e.levels[e.cursor].Value)
	}

	// A reflexive enter keeps the configured level instead of resetting it.
	pressEffort(e, tea.KeyEnter)
	if svc.effort != "xhigh" {
		t.Errorf("enter on the active stop must keep the level, got %q", svc.effort)
	}
}

// The stops and the cursor come from one read, so a change mid-open can't strand the cursor on default.
func TestEffortSliderReadsTheLevelOnce(t *testing.T) {
	svc := &peerEffort{supported: []string{"low", "medium", "high"}, reads: []string{"xhigh", "max"}}
	e := newEffortSurface(svc, false)
	if got := e.levels[e.cursor].Value; got != "xhigh" {
		t.Fatalf("slider opened on %q, want the xhigh stop it inserted", got)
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

// Confirming notes the level, brings the transcript down to it, and runs what queued behind.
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
	noted := slices.ContainsFunc(m.cur().items, func(it transcriptItem) bool {
		n, ok := it.(*noticeItem)
		return ok && n.text == "Effort set to default"
	})
	if !noted {
		t.Error("confirming must note the new level in the transcript")
	}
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
