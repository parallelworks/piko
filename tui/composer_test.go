package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestInputBoxViewAgentFrame(t *testing.T) {
	child := &agentSession{id: "task-2", name: "Review auth changes", color: "green"}
	got := inputBoxView(40, "> hi", child)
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
	top, _, _ := strings.Cut(inputBoxView(40, "> hi", plain), "\n")
	if stripped := ansi.Strip(top); !strings.HasPrefix(stripped, "─ @task-3 ─") {
		t.Errorf("a name equal to the id repeats on the chip: %q", stripped)
	}
	if !strings.Contains(top, dimSGR) || !strings.Contains(top, "\x1b[1m@task-3") {
		t.Errorf("an uncolored child should keep dim rules with a bold handle: %q", top)
	}

	long := &agentSession{id: "task-4", name: strings.Repeat("x", 60) + "\nsecond line", color: "blue"}
	top, _, _ = strings.Cut(inputBoxView(80, "> hi", long), "\n")
	top = ansi.Strip(top)
	if !strings.Contains(top, strings.Repeat("x", 37)+"... ─") || ansi.StringWidth(top) != 80 {
		t.Errorf("a long name should clip and keep the rule full width: %q", top)
	}

	if got := inputBoxView(40, "> hi", nil); got != ruleLine(40)+"\n> hi\n"+ruleLine(40) {
		t.Errorf("no agent should keep the plain frame: %q", got)
	}
}
