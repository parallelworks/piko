package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestInputBoxViewAgentFrame(t *testing.T) {
	child := &agentSession{id: "task-2", name: "Review auth changes", color: "green"}
	got := inputBoxView(40, "> hi", child, "")
	lines := strings.Split(got, "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %d, want 3:\n%s", len(lines), got)
	}
	if top := ansi.Strip(lines[0]); !strings.HasPrefix(top, "─ @task-2 · Review auth changes ─") {
		t.Errorf("top rule = %q, want the @handle and name chip", top)
	}
	for i, ln := range []string{lines[0], lines[2]} {
		if w := ansi.StringWidth(ln); w != 40 {
			t.Errorf("rule %d width = %d, want 40: %q", i, w, ln)
		}
		if !strings.Contains(ln, "\x1b[92m") {
			t.Errorf("rule %d is not in the agent color: %q", i, ln)
		}
	}
	if !strings.Contains(lines[0], "\x1b[1;92m@task-2") {
		t.Errorf("the handle is not bold in the agent color: %q", lines[0])
	}
	if lines[1] != "> hi" {
		t.Errorf("body = %q, want untouched", lines[1])
	}
}

func TestInputBoxViewAgentFrameFallbacks(t *testing.T) {
	plain := &agentSession{id: "task-3", name: "task-3"}
	top, _, _ := strings.Cut(inputBoxView(40, "> hi", plain, ""), "\n")
	if stripped := ansi.Strip(top); !strings.HasPrefix(stripped, "─ @task-3 ─") {
		t.Errorf("a name equal to the id repeats on the chip: %q", stripped)
	}
	if !strings.Contains(top, dimSGR) || !strings.Contains(top, "\x1b[1m@task-3") {
		t.Errorf("an uncolored child should keep dim rules with a bold handle: %q", top)
	}

	long := &agentSession{id: "task-4", name: strings.Repeat("x", 60) + "\nsecond line", color: "blue"}
	top, _, _ = strings.Cut(inputBoxView(80, "> hi", long, ""), "\n")
	top = ansi.Strip(top)
	if !strings.Contains(top, strings.Repeat("x", 37)+"... ─") || ansi.StringWidth(top) != 80 {
		t.Errorf("a long name should clip and keep the rule full width: %q", top)
	}

	wide := &agentSession{id: "task-5", name: strings.Repeat("設", 60), color: "blue"}
	top, _, _ = strings.Cut(inputBoxView(80, "> hi", wide, ""), "\n")
	if ansi.StringWidth(top) != 80 {
		t.Errorf("a wide-character name should clip by cell width: %q", ansi.Strip(top))
	}

	if got := inputBoxView(40, "> hi", nil, ""); got != ruleLine(40)+"\n> hi\n"+ruleLine(40) {
		t.Errorf("no agent should keep the plain frame: %q", got)
	}
}

func TestInputBoxViewSessionNameChip(t *testing.T) {
	top, _, _ := strings.Cut(inputBoxView(40, "> hi", nil, "Config loader errors"), "\n")
	if stripped := ansi.Strip(top); stripped != strings.Repeat("─", 17)+" Config loader errors ─" {
		t.Errorf("top rule = %q, want the label right-aligned", stripped)
	}
	if !strings.Contains(top, dimSGR) {
		t.Errorf("the label should keep the dim rule style: %q", top)
	}
}

func TestInputBoxViewSessionNameChipBesideAgent(t *testing.T) {
	child := &agentSession{id: "task-2", name: "Review auth changes", color: "green"}
	top, _, _ := strings.Cut(inputBoxView(80, "> hi", child, "Config loader errors"), "\n")
	stripped := ansi.Strip(top)
	if !strings.HasPrefix(stripped, "─ @task-2 · Review auth changes ─") || !strings.HasSuffix(stripped, "─ Config loader errors ─") {
		t.Errorf("top rule = %q, want the agent chip left and the label right", stripped)
	}
	if w := ansi.StringWidth(top); w != 80 {
		t.Errorf("top rule width = %d, want 80: %q", w, top)
	}
	if !strings.Contains(top, "\x1b[92m Config loader errors ─") {
		t.Errorf("the label should take the agent color: %q", top)
	}
}

func TestInputBoxViewSessionNameChipFits(t *testing.T) {
	long := strings.Repeat("x", 60)
	top, _, _ := strings.Cut(inputBoxView(80, "> hi", nil, long), "\n")
	if stripped := ansi.Strip(top); !strings.HasSuffix(stripped, "─ "+strings.Repeat("x", 37)+"... ─") || ansi.StringWidth(top) != 80 {
		t.Errorf("a long label should clip and keep the rule full width: %q", stripped)
	}

	top, _, _ = strings.Cut(inputBoxView(30, "> hi", nil, long), "\n")
	if stripped := ansi.Strip(top); stripped != "─ "+strings.Repeat("x", 23)+"... ─" {
		t.Errorf("a narrow rule should clip the label to what fits: %q", stripped)
	}

	child := &agentSession{id: "task-2", name: "Review auth changes", color: "green"}
	top, _, _ = strings.Cut(inputBoxView(38, "> hi", child, "Config loader errors"), "\n")
	if stripped := ansi.Strip(top); stripped != "─ @task-2 · Review auth changes ──────" {
		t.Errorf("no room beside the agent chip should drop the label: %q", stripped)
	}

	top, _, _ = strings.Cut(inputBoxView(39, "> hi", child, "Fix"), "\n")
	if stripped := ansi.Strip(top); stripped != "─ @task-2 · Review auth changes ─ Fix ─" {
		t.Errorf("a short label that fits should not be dropped: %q", stripped)
	}

	wide := strings.Repeat("設", 30)
	top, _, _ = strings.Cut(inputBoxView(40, "> hi", nil, wide), "\n")
	if stripped := ansi.Strip(top); ansi.StringWidth(top) != 40 || !strings.HasSuffix(stripped, "設... ─") {
		t.Errorf("a wide-character label should clip by cell width: %q", stripped)
	}

	top, _, _ = strings.Cut(inputBoxView(40, "> hi", nil, "Lease\x07\x1b[31m takeover"), "\n")
	if stripped := ansi.Strip(top); !strings.HasSuffix(stripped, "─ Lease[31m takeover ─") {
		t.Errorf("control characters should be stripped from the label: %q", stripped)
	}
}
