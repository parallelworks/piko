package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestParseEffort(t *testing.T) {
	cases := []struct {
		in    string
		want  string
		valid bool
	}{
		{"default", "", true},
		{"DEFAULT", "", true},
		{" high ", "high", true},
		{"xhigh", "xhigh", true},
		{"max", "max", true},
		{"minimal", "minimal", true},
		{"none", "none", true},
		{"turbo", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := ParseEffort(c.in)
		if got != c.want || ok != c.valid {
			t.Errorf("ParseEffort(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.valid)
		}
	}
}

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

func TestEffortChoices(t *testing.T) {
	if got := EffortChoices([]string{"low", "high"}); !slices.Equal(got, []string{"default", "low", "high"}) {
		t.Errorf("choices = %v", got)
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
	// A stored level the current model's slider doesn't offer lands on the
	// default stop rather than out of range.
	narrow := EffortSliderLevels([]string{"low", "medium"})
	if got := effortIndex("xhigh", narrow); got != 0 {
		t.Errorf("effortIndex(xhigh, narrow) = %d, want 0", got)
	}
}

func TestEffortSliderRowsMarkerTracksSelection(t *testing.T) {
	levels := EffortSliderLevels(nil)
	for cursor := range levels {
		rows, _ := effortSliderRows(cursor, levels)
		if len(rows) != 3 {
			t.Fatalf("expected 3 slider rows, got %d", len(rows))
		}
		header, rule, labels := ansi.Strip(rows[0]), ansi.Strip(rows[1]), ansi.Strip(rows[2])

		if !strings.HasPrefix(header, "Faster") || !strings.HasSuffix(header, "Smarter") {
			t.Errorf("header = %q, want Faster…Smarter", header)
		}
		marker := strings.IndexRune(rule, '▲')
		if marker < 0 {
			t.Fatalf("cursor %d: rule has no marker: %q", cursor, rule)
		}
		// Layout-derived, not strings.Index: "high" is a substring of "xhigh".
		label := levels[cursor].Label
		start := effortSliderLayout(cursor, levels).starts[cursor]
		if !strings.HasPrefix(labels[start:], label) {
			t.Fatalf("cursor %d: label %q not at col %d of %q", cursor, label, start, labels)
		}
		// The marker column must sit within the selected label's span. Rune
		// offsets, not byte offsets: the rule row is multi-byte "─"s.
		markerCol := len([]rune(rule[:marker]))
		if markerCol < start || markerCol >= start+len(label) {
			t.Errorf("cursor %d: marker at col %d, label %q spans [%d,%d)", cursor, markerCol, label, start, start+len(label))
		}
	}
}

func TestEffortMaxChip(t *testing.T) {
	levels := EffortSliderLevels(nil)
	maxStop := len(levels) - 1

	chipRows, _ := effortSliderRows(maxStop, levels)
	plainRows, _ := effortSliderRows(0, levels)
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

func TestEffortCloudFillsPanel(t *testing.T) {
	cloudBlocks := func(view string) int {
		return strings.Count(ansi.Strip(view), "▀")
	}

	levels := EffortSliderLevels(nil)
	sc := composer{effortCursor: len(levels) - 1, effortLevels: levels}
	sc.effortWavePhase = effortBurstTicks + 2

	view := sc.effortView(120)
	if cloudBlocks(view) == 0 {
		t.Fatal("max view must fill the panel body with cloud blocks")
	}
	for _, l := range levels {
		if !strings.Contains(ansi.Strip(view), l.Label) {
			t.Fatalf("slider label %q lost under the cloud", l.Label)
		}
	}

	// The cloud drifts: a later phase renders a different field.
	later := sc
	later.effortWavePhase = effortBurstTicks + 5
	if later.effortView(120) == view {
		t.Error("settled phases rendered identically; the cloud does not drift")
	}

	// The landing bloom starts small: the opening frame reveals less than the
	// settled wash.
	opening := sc
	opening.effortWavePhase = 2
	if cloudBlocks(opening.effortView(120)) >= cloudBlocks(view) {
		t.Error("the bloom must reveal the wash progressively")
	}

	// No cloud off the max stop.
	plainView := composer{effortCursor: 0, effortLevels: levels}
	if cloudBlocks(plainView.effortView(120)) != 0 {
		t.Error("cloud must only render while max is highlighted")
	}
}

func TestEffortWaveLoop(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", effort: "max"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)

	updated, cmd := m.submitMessage("/effort")
	m = updated.(FSModel)
	if !effortMaxSelected(m.effortCursor, m.effortLevels) {
		t.Fatal("cursor should open on the max stop")
	}
	if cmd == nil {
		t.Fatal("opening the slider on max must arm the wave tick")
	}

	next, cmd := m.Update(effortWaveMsg{gen: m.effortWaveGen})
	m = next.(FSModel)
	if m.effortWavePhase != 1 || cmd == nil {
		t.Fatalf("a live tick must advance the phase and re-arm, got phase %d", m.effortWavePhase)
	}

	next, cmd = m.Update(effortWaveMsg{gen: m.effortWaveGen - 1})
	m = next.(FSModel)
	if m.effortWavePhase != 1 || cmd != nil {
		t.Fatalf("a stale-generation tick must die, got phase %d", m.effortWavePhase)
	}

	// Moving off max lets the loop die at its next tick.
	next, _ = m.handleEffortKey(tea.KeyPressMsg{Code: tea.KeyLeft})
	m = next.(FSModel)
	next, cmd = m.Update(effortWaveMsg{gen: m.effortWaveGen})
	m = next.(FSModel)
	if cmd != nil {
		t.Fatal("the wave must stop once max is no longer highlighted")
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
	agent := &stubAgent{mode: "accept-edits", effort: "medium", supportedEfforts: []string{"low", "medium", "high"}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)

	updated, _ := m.submitMessage("/effort")
	m = updated.(FSModel)
	if m.state != stateEffortSelect {
		t.Fatalf("state = %d, want stateEffortSelect", m.state)
	}
	// Stops are the model's set: default, low, medium, high.
	if len(m.effortLevels) != 4 {
		t.Fatalf("levels = %d, want 4 (default + the model's set)", len(m.effortLevels))
	}
	if m.effortCursor != 2 {
		t.Fatalf("cursor = %d, want 2 (the current level, medium)", m.effortCursor)
	}

	// Update() relayouts after every message in production; the direct
	// submitMessage call above bypassed it, so refresh the footer cache.
	m.relayout()
	view := m.View().Content
	if !strings.Contains(view, "Effort") || !strings.Contains(view, "←/→ to adjust") {
		t.Error("effort panel missing title or hint")
	}
	if strings.Contains(ansi.Strip(view), "xhigh") {
		t.Error("slider must not offer levels the model does not support")
	}

	updated, _ = m.handleEffortKey(tea.KeyPressMsg{Code: tea.KeyRight})
	m = updated.(FSModel)
	updated, _ = m.handleEffortKey(tea.KeyPressMsg{Code: tea.KeyRight})
	m = updated.(FSModel)
	if m.effortCursor != 3 {
		t.Fatalf("cursor = %d, want 3 (clamped at the last stop)", m.effortCursor)
	}

	updated, _ = m.handleEffortKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(FSModel)
	if m.state != stateReady {
		t.Fatalf("state = %d, want stateReady after confirm", m.state)
	}
	if agent.effort != "high" {
		t.Errorf("agent effort = %q, want high", agent.effort)
	}
	if agent.savedEffort != "high" {
		t.Errorf("saved effort = %q, want high", agent.savedEffort)
	}
}

func TestEffortSliderRepresentsUnsupportedActiveLevel(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", effort: "xhigh", supportedEfforts: []string{"low", "medium", "high"}}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)

	updated, _ := m.submitMessage("/effort")
	m = updated.(FSModel)
	if len(m.effortLevels) != 5 {
		t.Fatalf("levels = %d, want 5 (the model's set plus the active level)", len(m.effortLevels))
	}
	if m.effortCursor != 4 || m.effortLevels[4].Value != "xhigh" {
		t.Fatalf("cursor = %d on %q, want the active level highlighted", m.effortCursor, m.effortLevels[m.effortCursor].Value)
	}

	// A reflexive enter keeps the configured level instead of resetting it.
	m.handleEffortKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if agent.effort != "xhigh" {
		t.Errorf("enter on the active stop must keep the level, got %q", agent.effort)
	}
}

func TestEffortSliderUnknownModelOffersFullVocabulary(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", effort: "high"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)

	updated, _ := m.submitMessage("/effort")
	m = updated.(FSModel)
	if len(m.effortLevels) != 8 {
		t.Fatalf("levels = %d, want 8 (default + full vocabulary)", len(m.effortLevels))
	}
	if m.effortCursor != 5 {
		t.Fatalf("cursor = %d, want 5 (the current level, high)", m.effortCursor)
	}
}

func TestEffortSliderEscCancels(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", effort: "low"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)

	updated, _ := m.submitMessage("/effort")
	m = updated.(FSModel)
	updated, _ = m.handleEffortKey(tea.KeyPressMsg{Code: tea.KeyLeft})
	m = updated.(FSModel)
	updated, _ = m.handleEffortKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(FSModel)

	if m.state != stateReady {
		t.Fatalf("state = %d, want stateReady after esc", m.state)
	}
	if agent.effort != "low" {
		t.Errorf("esc must not change the effort, got %q", agent.effort)
	}
	if agent.savedEffort != "" {
		t.Errorf("esc must not persist anything, got %q", agent.savedEffort)
	}
}

func TestStatusLineShowsEffort(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", effort: "high"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)

	if line := ansi.Strip(m.statusLine()); !strings.Contains(line, "effort: high") {
		t.Errorf("status line missing effort, got: %s", line)
	}

	// The gateway may apply a translated level; the line shows the effective one.
	agent.appliedEffort = "low"
	if line := ansi.Strip(m.statusLine()); !strings.Contains(line, "effort: low") {
		t.Errorf("status line must show the applied level, got: %s", line)
	}

	agent.appliedEffort = ""
	agent.effortInactive = true
	if line := ansi.Strip(m.statusLine()); !strings.Contains(line, "effort: high (dropped)") {
		t.Errorf("status line must mark a dropped effort, got: %s", line)
	}

	agent.effortInactive = false
	agent.effort = ""
	if line := ansi.Strip(m.statusLine()); strings.Contains(line, "effort:") {
		t.Errorf("default effort must stay off the status line, got: %s", line)
	}
}

func TestEffortWashCoversStatusLine(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits", effort: "max"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)

	updated, _ := m.submitMessage("/effort")
	m = updated.(FSModel)
	m.effortWavePhase = effortBurstTicks + 5

	footer, _ := m.footerView()
	lines := strings.Split(strings.TrimRight(footer, "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(ansi.Strip(last), "effort: max") {
		t.Fatalf("status content lost under the wash, got: %q", ansi.Strip(last))
	}
	if !strings.Contains(last, "▀") {
		t.Error("the settled wash must cover the status line row")
	}
}

func TestEffortInlineArgBypassesSlider(t *testing.T) {
	agent := &stubAgent{mode: "accept-edits"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent})
	m = sizedFS(t, m, 100, 30)

	updated, _ := m.submitMessage("/effort high")
	m = updated.(FSModel)
	if m.state == stateEffortSelect {
		t.Fatal("/effort with an argument must not open the slider")
	}
}
