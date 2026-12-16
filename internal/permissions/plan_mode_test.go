package permissions

import (
	"encoding/json"
	"testing"
)

func TestIsPlanFile(t *testing.T) {
	cases := map[string]bool{
		"PLAN.md":          true,
		"plan.md":          true,
		"Plan.MD":          true,
		"docs/plans/v2.md": true,
		"plans/x.md":       true,
		// The absolute form the harness hands the model; a plan file it cannot
		// write is a plan mode that cannot save anything.
		"/home/dev/.local/state/pw/plans/add-gzip-20260810.md": true,
		"src/plan.go": false,
		"README.md":   false,
		"":            false,
	}
	for p, want := range cases {
		if got := IsPlanFile(p); got != want {
			t.Errorf("IsPlanFile(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestDecidePlanLspAllowed(t *testing.T) {
	if d := decidePlan("lsp_definition", json.RawMessage(`{}`)); !d.Allow {
		t.Errorf("lsp_* should be allowed in plan mode, got %+v", d)
	}
}

func TestDecidePlanGoalToolsAllowed(t *testing.T) {
	for _, tool := range []string{"get_goal", "create_goal", "update_goal"} {
		if d := decidePlan(tool, json.RawMessage(`{}`)); !d.Allow {
			t.Errorf("%s should be allowed in plan mode, got %+v", tool, d)
		}
	}
}

func TestDecidePlanBackgroundWorkToolsAllowed(t *testing.T) {
	for _, tool := range []string{"BashOutput", "KillShell", "TaskStop"} {
		if d := decidePlan(tool, json.RawMessage(`{}`)); !d.Allow {
			t.Errorf("%s should be allowed in plan mode, got %+v", tool, d)
		}
	}
}

func TestExtractCommand(t *testing.T) {
	if got := extractCommand(json.RawMessage(`{"command":"git log"}`)); got != "git log" {
		t.Errorf("extractCommand = %q, want %q", got, "git log")
	}
	if got := extractCommand(json.RawMessage(`{}`)); got != "" {
		t.Errorf("extractCommand of empty args = %q, want empty", got)
	}
}

func TestExtractPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`{"path":"a"}`, "a"},
		{`{"file_path":"b"}`, "b"},
		{`{"path":"a","file_path":"b"}`, "a"},
		{`{}`, ""},
	}
	for _, tt := range cases {
		if got := extractPath(json.RawMessage(tt.in)); got != tt.want {
			t.Errorf("extractPath(%s) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
