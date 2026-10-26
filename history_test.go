package code

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

func inputTexts(entries []tui.InputEntry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Text)
	}
	return out
}

func TestInputHistoryRoundTrip(t *testing.T) {
	setTestHome(t)
	ws := "/work/space"

	if got := LoadInputHistory(ws); got != nil {
		t.Fatalf("unwritten workspace should have nil history, got %v", got)
	}

	want := []string{"first", "second", "a\nmultiline"}
	for _, p := range want {
		if err := AppendInputHistory(ws, tui.InputEntry{Text: p}); err != nil {
			t.Fatalf("append %q: %v", p, err)
		}
	}

	got := inputTexts(LoadInputHistory(ws))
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
	setTestHome(t)
	if err := AppendInputHistory("/ws/a", tui.InputEntry{Text: "alpha"}); err != nil {
		t.Fatal(err)
	}
	if err := AppendInputHistory("/ws/b", tui.InputEntry{Text: "beta"}); err != nil {
		t.Fatal(err)
	}

	if got := inputTexts(LoadInputHistory("/ws/a")); len(got) != 1 || got[0] != "alpha" {
		t.Errorf("/ws/a history = %v, want [alpha]", got)
	}
	if got := inputTexts(LoadInputHistory("/ws/b")); len(got) != 1 || got[0] != "beta" {
		t.Errorf("/ws/b history = %v, want [beta]", got)
	}
}

func TestInputHistoryLoadCap(t *testing.T) {
	setTestHome(t)
	ws := "/capped"
	for i := range maxInputHistory + 50 {
		if err := AppendInputHistory(ws, tui.InputEntry{Text: fmt.Sprintf("p%d", i)}); err != nil {
			t.Fatal(err)
		}
	}

	got := inputTexts(LoadInputHistory(ws))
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
	setTestHome(t)
	ws := "/compact"
	for i := range 2*maxInputHistory + 10 {
		if err := AppendInputHistory(ws, tui.InputEntry{Text: fmt.Sprintf("p%d", i)}); err != nil {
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

// An entry naming no paste stays a bare string older builds read; one naming pastes round-trips them.
func TestInputHistoryKeepsPastes(t *testing.T) {
	setTestHome(t)
	ws := "/pastes"
	plain := tui.InputEntry{Text: "plain"}
	pasted := tui.InputEntry{Text: "[Pasted text #1 +2 lines] fix", Pastes: []serverapi.PasteRef{{Placeholder: "[Pasted text #1 +2 lines]", Id: 1, Session: "s1"}}}
	for _, e := range []tui.InputEntry{plain, pasted} {
		if err := AppendInputHistory(ws, e); err != nil {
			t.Fatal(err)
		}
	}

	if got := LoadInputHistory(ws); !reflect.DeepEqual(got, []tui.InputEntry{plain, pasted}) {
		t.Fatalf("history = %v", got)
	}
	path, err := historyFilePath(ws)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(string(data), "\n"); first != `"plain"` {
		t.Errorf("plain entry on disk = %s, want a bare string", first)
	}
}
