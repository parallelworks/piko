package code

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/settings"
)

func newPermissionsTestAgent(t *testing.T) *Agent {
	t.Helper()
	setTestHome(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	return NewAgent(AgentConfig{
		Mode:         permissions.ModeAcceptEdits,
		AllowedTools: []string{"Bash(git status:*)"},
	})
}

func TestHandlePermissionsListAddRemove(t *testing.T) {
	agent := newPermissionsTestAgent(t)

	out, err := handlePermissions(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Bash(git status:*)") {
		t.Fatalf("list missing startup rule:\n%s", out)
	}

	if out, err = handlePermissions(t.Context(), agent, "add Bash(go test:*)"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Added") {
		t.Fatalf("unexpected add output: %q", out)
	}
	if got := agent.AllowedRules(); !slices.Contains(got, "Bash(go test:*)") {
		t.Fatalf("rule not applied to session: %v", got)
	}
	if saved := settings.LoadCode().AllowedTools; !slices.Contains(saved, "Bash(go test:*)") {
		t.Fatalf("rule not persisted to user settings: %v", saved)
	}
	if d := agent.engine.Decide("Bash", json.RawMessage(`{"command":"go test ./..."}`)); !d.Allow || d.NeedsConfirm {
		t.Fatalf("added rule does not pre-approve live decisions: %+v", d)
	}

	if out, _ = handlePermissions(t.Context(), agent, "add Bash(go test:*)"); !strings.Contains(out, "already") {
		t.Fatalf("duplicate add not rejected: %q", out)
	}
	if out, _ = handlePermissions(t.Context(), agent, "add Bash(broken"); !strings.Contains(out, "malformed") {
		t.Fatalf("malformed rule not rejected: %q", out)
	}

	if out, err = handlePermissions(t.Context(), agent, "remove 2"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Removed allow rule: Bash(go test:*)") {
		t.Fatalf("unexpected remove-by-number output: %q", out)
	}
	if got := agent.AllowedRules(); slices.Contains(got, "Bash(go test:*)") {
		t.Fatalf("rule still in session after remove: %v", got)
	}
	if saved := settings.LoadCode().AllowedTools; slices.Contains(saved, "Bash(go test:*)") {
		t.Fatalf("rule still persisted after remove: %v", saved)
	}

	if out, _ = handlePermissions(t.Context(), agent, "remove 9"); !strings.Contains(out, "No rule number 9") {
		t.Fatalf("out-of-range number not rejected: %q", out)
	}

	if out, err = handlePermissions(t.Context(), agent, "remove Bash(git status:*)"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Removed") || len(agent.AllowedRules()) != 0 {
		t.Fatalf("flag-sourced rule not removed for session: %q %v", out, agent.AllowedRules())
	}

	if out, _ = handlePermissions(t.Context(), agent, "remove Bash(nope)"); !strings.Contains(out, "not found") {
		t.Fatalf("unknown rule removal not rejected: %q", out)
	}
}

func TestHandlePermissionsModeNameRedirects(t *testing.T) {
	agent := newPermissionsTestAgent(t)

	out, err := handlePermissions(t.Context(), agent, "bypass-permissions")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "shift+tab") {
		t.Fatalf("expected pointer to shift+tab, got %q", out)
	}
	if got := agent.PermissionModeString(); got != "accept-edits" {
		t.Fatalf("mode changed to %q; /permissions must not set modes", got)
	}
}
