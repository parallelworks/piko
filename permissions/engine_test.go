package permissions

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCapabilityFor(t *testing.T) {
	cases := map[string]Capability{
		"EditFile":     CapEdit,
		"WriteFile":    CapEdit,
		"NotebookEdit": CapEdit,
		"Bash":         CapBash,
		"ReadFile":     CapRead,
		"GlobSearch":   CapRead,
		"WebFetch":     CapRead,
		"Skill":        CapRead,
		"lsp_hover":    CapRead,

		"mcp__example__sample_tool": CapMCP,
	}
	for tool, want := range cases {
		if got := CapabilityFor(tool); got != want {
			t.Errorf("CapabilityFor(%q) = %v, want %v", tool, got, want)
		}
	}
}

func TestEngineDecide(t *testing.T) {
	tests := []struct {
		name        string
		mode        Mode
		tool        string
		args        string
		wantAllow   bool
		wantConfirm bool
		reasonHas   string
	}{
		{"ro/read", ModeReadOnly, "ReadFile", `{}`, true, false, ""},
		{"ro/web", ModeReadOnly, "WebFetch", `{}`, true, false, ""},
		{"ro/edit", ModeReadOnly, "EditFile", `{}`, false, false, "read-only"},
		{"ro/write", ModeReadOnly, "WriteFile", `{}`, false, false, "read-only"},
		{"ro/bash", ModeReadOnly, "Bash", `{}`, false, false, "read-only"},

		{"ae/read", ModeAcceptEdits, "ReadFile", `{}`, true, false, ""},
		{"ae/edit", ModeAcceptEdits, "EditFile", `{}`, true, false, ""},
		{"ae/write", ModeAcceptEdits, "WriteFile", `{}`, true, false, ""},
		{"ae/bash", ModeAcceptEdits, "Bash", `{"command":"ls"}`, true, true, ""},

		{"bypass/edit", ModeBypass, "EditFile", `{}`, true, false, ""},
		{"bypass/bash", ModeBypass, "Bash", `{"command":"rm -rf /"}`, true, false, ""},
		{"bypass/write", ModeBypass, "WriteFile", `{}`, true, false, ""},

		{"plan/read", ModePlan, "ReadFile", `{}`, true, false, ""},
		{"plan/glob", ModePlan, "GlobSearch", `{}`, true, false, ""},
		{"plan/bash", ModePlan, "Bash", `{"command":"ls"}`, false, false, "forbids shell"},
		{"plan/edit-planmd", ModePlan, "EditFile", `{"path":"PLAN.md"}`, true, false, ""},
		{"plan/edit-plansdir", ModePlan, "EditFile", `{"path":"docs/plans/x.md"}`, true, false, ""},
		{"plan/edit-src", ModePlan, "EditFile", `{"path":"src/main.go"}`, false, false, "plan files"},
		{"plan/write-planmd", ModePlan, "WriteFile", `{"file_path":"plan.md"}`, true, false, ""},

		{"ro/mcp", ModeReadOnly, "mcp__x__t", `{}`, false, false, "read-only"},
		{"ae/mcp", ModeAcceptEdits, "mcp__x__t", `{}`, true, true, "MCP tool"},
		{"bypass/mcp", ModeBypass, "mcp__x__t", `{}`, true, false, ""},
		{"plan/mcp", ModePlan, "mcp__x__t", `{}`, false, false, "plan mode"},
	}
	e := NewEngine(ModeReadOnly, nil)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e.SetMode(tt.mode)
			d := e.Decide(tt.tool, json.RawMessage(tt.args))
			if d.Allow != tt.wantAllow {
				t.Errorf("Allow = %v, want %v (reason %q)", d.Allow, tt.wantAllow, d.Reason)
			}
			if d.NeedsConfirm != tt.wantConfirm {
				t.Errorf("NeedsConfirm = %v, want %v", d.NeedsConfirm, tt.wantConfirm)
			}
			if tt.reasonHas != "" && !strings.Contains(d.Reason, tt.reasonHas) {
				t.Errorf("Reason = %q, want substring %q", d.Reason, tt.reasonHas)
			}
		})
	}
}

func TestDecideAllowlistShortCircuit(t *testing.T) {
	e := NewEngine(ModeReadOnly, NewAllowlist([]string{"Bash(git status:*)"}))
	if d := e.Decide("Bash", json.RawMessage(`{"command":"git status -s"}`)); !d.Allow || d.NeedsConfirm {
		t.Errorf("allowlisted bash in read-only: got %+v, want allowed without confirm", d)
	}
	if d := e.Decide("Bash", json.RawMessage(`{"command":"rm -rf /"}`)); d.Allow {
		t.Errorf("non-allowlisted bash in read-only should be denied, got %+v", d)
	}
}

func TestDecideAllowlistIgnoredInPlan(t *testing.T) {
	e := NewEngine(ModePlan, NewAllowlist([]string{"Bash(git status:*)"}))
	if d := e.Decide("Bash", json.RawMessage(`{"command":"git status"}`)); d.Allow {
		t.Errorf("plan mode must deny Bash even when allowlisted, got %+v", d)
	}
}

func TestDecideAllowlistMCP(t *testing.T) {
	e := NewEngine(ModeAcceptEdits, NewAllowlist([]string{"mcp__example__sample_tool"}))
	if d := e.Decide("mcp__example__sample_tool", json.RawMessage(`{}`)); !d.Allow || d.NeedsConfirm {
		t.Errorf("allowlisted MCP tool: got %+v, want allowed without confirm", d)
	}
	if d := e.Decide("mcp__example__other", json.RawMessage(`{}`)); !d.Allow || !d.NeedsConfirm {
		t.Errorf("non-allowlisted MCP tool in accept-edits should need confirm, got %+v", d)
	}
}

func TestSetModeReflected(t *testing.T) {
	e := NewEngine(ModeReadOnly, nil)
	if d := e.Decide("EditFile", json.RawMessage(`{}`)); d.Allow {
		t.Fatal("EditFile should be denied in read-only")
	}
	e.SetMode(ModeAcceptEdits)
	if d := e.Decide("EditFile", json.RawMessage(`{}`)); !d.Allow {
		t.Fatal("EditFile should be allowed after switching to accept-edits")
	}
}

func TestSetAllowlistSwapsLive(t *testing.T) {
	e := NewEngine(ModeAcceptEdits, nil)
	args := json.RawMessage(`{"command":"git status"}`)
	if d := e.Decide("Bash", args); !d.NeedsConfirm {
		t.Fatalf("expected confirm before allowlisting, got %+v", d)
	}
	e.SetAllowlist(NewAllowlist([]string{"Bash(git status:*)"}))
	if d := e.Decide("Bash", args); !d.Allow || d.NeedsConfirm {
		t.Fatalf("expected pre-approval after allowlisting, got %+v", d)
	}
	e.SetAllowlist(nil)
	if d := e.Decide("Bash", args); !d.NeedsConfirm {
		t.Fatalf("expected confirm after clearing allowlist, got %+v", d)
	}
}
