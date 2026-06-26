package code

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestInputHistoryRoundTrip(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ws := "/work/space"

	if got := LoadInputHistory(ws); got != nil {
		t.Fatalf("unwritten workspace should have nil history, got %v", got)
	}

	want := []string{"first", "second", "a\nmultiline"}
	for _, p := range want {
		if err := AppendInputHistory(ws, p); err != nil {
			t.Fatalf("append %q: %v", p, err)
		}
	}

	got := LoadInputHistory(ws)
	if len(got) != len(want) {
		t.Fatalf("history = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("history[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestInputHistoryPerWorkspaceIsolation(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := AppendInputHistory("/ws/a", "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := AppendInputHistory("/ws/b", "beta"); err != nil {
		t.Fatal(err)
	}

	if got := LoadInputHistory("/ws/a"); len(got) != 1 || got[0] != "alpha" {
		t.Errorf("/ws/a history = %v, want [alpha]", got)
	}
	if got := LoadInputHistory("/ws/b"); len(got) != 1 || got[0] != "beta" {
		t.Errorf("/ws/b history = %v, want [beta]", got)
	}
}

func TestInputHistoryLoadCap(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ws := "/capped"
	for i := 0; i < maxInputHistory+50; i++ {
		if err := AppendInputHistory(ws, fmt.Sprintf("p%d", i)); err != nil {
			t.Fatal(err)
		}
	}

	got := LoadInputHistory(ws)
	if len(got) != maxInputHistory {
		t.Fatalf("loaded %d entries, want cap %d", len(got), maxInputHistory)
	}
	if got[0] != "p50" {
		t.Errorf("oldest kept entry = %q, want p50 (older ones dropped)", got[0])
	}
	if last := got[len(got)-1]; last != fmt.Sprintf("p%d", maxInputHistory+49) {
		t.Errorf("newest entry = %q, want p%d", last, maxInputHistory+49)
	}
}

func TestInputHistoryCompactsOversizedFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ws := "/compact"
	for i := 0; i < 2*maxInputHistory+10; i++ {
		if err := AppendInputHistory(ws, fmt.Sprintf("p%d", i)); err != nil {
			t.Fatal(err)
		}
	}

	// Loading an oversized file trims in memory and rewrites it down to the cap.
	if got := LoadInputHistory(ws); len(got) != maxInputHistory {
		t.Fatalf("loaded %d entries, want %d", len(got), maxInputHistory)
	}

	path, err := historyFilePath(ws)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if lines := len(strings.Split(strings.TrimSpace(string(data)), "\n")); lines > maxInputHistory {
		t.Errorf("file not compacted: %d lines on disk, want <= %d", lines, maxInputHistory)
	}
}
