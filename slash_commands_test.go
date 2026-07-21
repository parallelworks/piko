package code

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/exp/golden"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/settings"
	parallelworks "github.com/parallelworks/sdk/go/v7"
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

func TestHandleEffort(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "m"})

	out, err := handleEffort(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Current effort: default") {
		t.Errorf("bare /effort should report the default level, got: %s", out)
	}

	out, err = handleEffort(t.Context(), agent, "HIGH")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Effort set to high") {
		t.Errorf("got: %s", out)
	}
	if agent.Effort() != "high" {
		t.Errorf("agent effort = %q, want high", agent.Effort())
	}
	if got := settings.LoadCode().Effort; got != "high" {
		t.Errorf("persisted effort = %q, want high", got)
	}

	out, err = handleEffort(t.Context(), agent, "default")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Effort set to default") {
		t.Errorf("got: %s", out)
	}
	if agent.Effort() != "" {
		t.Errorf("agent effort = %q, want empty (provider default)", agent.Effort())
	}

	out, err = handleEffort(t.Context(), agent, "turbo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Invalid effort level") {
		t.Errorf("got: %s", out)
	}
}

func TestHandleEffortCatalogValidation(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "org:prov/model-a"})
	agent.SetModelCatalog([]parallelworks.ModelEntry{
		{ID: "org:prov/model-a", ReasoningEfforts: []string{"low", "medium", "high"}},
	})

	out, err := handleEffort(t.Context(), agent, "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "not supported by model") || !strings.Contains(out, "low, medium, high") {
		t.Errorf("rejection must name the supported set, got: %s", out)
	}
	if agent.Effort() != "" {
		t.Errorf("a rejected level must not be applied, got %q", agent.Effort())
	}

	out, err = handleEffort(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "/effort <default|low|medium|high>") {
		t.Errorf("usage must list the model's levels, got: %s", out)
	}

	out, err = handleEffort(t.Context(), agent, "high")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Effort set to high") || agent.Effort() != "high" {
		t.Errorf("supported level must apply, got: %s", out)
	}

	if _, err = handleEffort(t.Context(), agent, "default"); err != nil {
		t.Fatal(err)
	}
	if agent.Effort() != "" {
		t.Error("default must always be accepted")
	}

	// A model without capability data passes any vocabulary level through.
	agent.SetModel("org:prov/mystery")
	out, err = handleEffort(t.Context(), agent, "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Effort set to xhigh") || agent.Effort() != "xhigh" {
		t.Errorf("unknown model must not gate levels, got: %s", out)
	}
}

func TestEffectiveEffort(t *testing.T) {
	agent := NewAgent(AgentConfig{Model: "m", Effort: "minimal"})
	if level, active := agent.EffectiveEffort(); level != "minimal" || !active {
		t.Fatalf("configured effort = (%q, %v), want (minimal, true)", level, active)
	}

	agent.recordAppliedEffort("low")
	if level, active := agent.EffectiveEffort(); level != "low" || !active {
		t.Fatalf("translated effort = (%q, %v), want (low, true)", level, active)
	}

	agent.recordAppliedEffort("")
	if level, active := agent.EffectiveEffort(); level != "minimal" || !active {
		t.Fatalf("a turn without a report must clear the applied level, got (%q, %v)", level, active)
	}

	agent.recordAppliedEffort("dropped:model-always-reasons")
	if level, active := agent.EffectiveEffort(); level != "minimal" || active {
		t.Fatalf("gateway-dropped effort = (%q, %v), want (minimal, false)", level, active)
	}

	agent.SetEffort("high")
	if level, active := agent.EffectiveEffort(); level != "high" || !active {
		t.Fatalf("SetEffort must clear the applied report, got (%q, %v)", level, active)
	}

	agent.setEffortDropped()
	if level, active := agent.EffectiveEffort(); level != "high" || active {
		t.Fatalf("latched effort = (%q, %v), want (high, false)", level, active)
	}

	agent.SetModel("m2")
	if level, active := agent.EffectiveEffort(); level != "high" || !active {
		t.Fatalf("a model switch must clear the drop, got (%q, %v)", level, active)
	}

	agent.SetEffort("")
	if level, active := agent.EffectiveEffort(); level != "" || !active {
		t.Fatalf("default effort = (%q, %v), want (\"\", true)", level, active)
	}
}

func TestEffortDroppedLatch(t *testing.T) {
	agent := NewAgent(AgentConfig{Model: "m1", Effort: "high"})
	if got := agent.requestEffort(); got != "high" {
		t.Fatalf("requestEffort = %q, want high", got)
	}

	agent.setEffortDropped()
	if got := agent.requestEffort(); got != "" {
		t.Fatalf("requestEffort after drop = %q, want empty", got)
	}
	if agent.Effort() != "high" {
		t.Fatal("the configured level must survive a per-model drop")
	}

	agent.SetModel("m2")
	if got := agent.requestEffort(); got != "high" {
		t.Fatalf("a model switch must clear the drop latch, got %q", got)
	}

	agent.setEffortDropped()
	agent.SetEffort("low")
	if got := agent.requestEffort(); got != "low" {
		t.Fatalf("changing the level must clear the drop latch, got %q", got)
	}
}

func TestProviderUsageCommandAvailability(t *testing.T) {
	agent := NewAgent(AgentConfig{Model: "bob:personal/gpt-5.6-sol"})
	agent.SetModelCatalog([]parallelworks.ModelEntry{
		{
			ID:            "bob:personal/gpt-5.6-sol",
			ProviderType:  new("custom"),
			ProviderOwner: new("bob"),
			ProviderName:  new("personal"),
			SupportsUsage: new(true),
		},
	})
	if !agent.ProviderUsageAvailable() {
		t.Fatal("usage command should be available for a provider that supports usage")
	}

	agent.SetModel("bob:custom/gpt-5.6-sol")
	if agent.ProviderUsageAvailable() {
		t.Fatal("usage command should not be available for an unsupported model")
	}
}

func TestGoldenProviderUsage(t *testing.T) {
	reset := time.Date(2026, time.July, 19, 12, 30, 0, 0, time.FixedZone("CDT", -5*60*60))
	out := formatProviderUsage(&parallelworks.AiProviderUsage{
		Plan: new("plus"),
		Limits: []parallelworks.AiProviderUsageLimit{
			{
				ID:            "primary",
				Kind:          "rate_limit",
				UsedPercent:   new(25.5),
				WindowMinutes: new(int64(300)),
				ResetsAt:      &reset,
			},
			{
				ID:            "secondary",
				Kind:          "rate_limit",
				UsedPercent:   new(80.0),
				WindowMinutes: new(int64(10080)),
			},
			{
				ID:    "monthly_credits",
				Kind:  "quota",
				Used:  new(123.0),
				Limit: new(1000.0),
				Unit:  new("credits"),
			},
		},
	}, time.FixedZone("CDT", -5*60*60))
	golden.RequireEqual(t, out)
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
