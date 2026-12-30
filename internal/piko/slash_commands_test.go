package piko

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/exp/golden"
	"github.com/parallelworks/piko/internal/builtinskills"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func rawAllowRules(a *Agent) []string {
	var raw []string
	for _, r := range a.PermissionRules() {
		if r.Kind == permissions.KindAllow {
			raw = append(raw, r.Raw)
		}
	}
	return raw
}

func newPermissionsTestAgent(t *testing.T) *Agent {
	t.Helper()
	setTestHome(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	return NewAgent(AgentConfig{
		Workspace: t.TempDir(),
		Mode:      permissions.ModeAcceptEdits,
		Rules:     []permissions.Rule{{Raw: "Bash(git status:*)", Source: permissions.SourceCLI, Kind: permissions.KindAllow}},
	})
}

func fileAllowRules(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var s settings.CodeSettings
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	return s.Rules("allow")
}

func TestBranchInCommandPalette(t *testing.T) {
	agent := NewAgent(AgentConfig{})
	if !slices.ContainsFunc(agent.PaletteCommands(), func(cmd serverapi.SlashCommand) bool {
		return cmd.Name == "branch" && strings.Contains(cmd.Description, "switch")
	}) || !externalLoopRunsCommand("branch") {
		t.Fatal("/branch is missing from the command palette")
	}
	out, err := agent.HandleSlashCommand(t.Context(), "branch", "")
	if err != nil || !strings.Contains(out, "interactive mode") {
		t.Fatalf("noninteractive /branch = %q, %v", out, err)
	}
}

func TestTheConversationKeepsOnlyBuiltInsWhoseRecordAResumeRebuilds(t *testing.T) {
	var kept []string
	for name := range SlashCommands() {
		if serverapi.RecordsOutput(name) {
			kept = append(kept, name)
		}
	}
	slices.Sort(kept)
	if want := []string{"approve", "fork", "goal", "plan", "subtask"}; !slices.Equal(kept, want) {
		t.Errorf("built-ins the conversation keeps = %v, want %v", kept, want)
	}
}

func TestHandleSlashCommandExplainsInvalidSkill(t *testing.T) {
	agent := NewAgent(AgentConfig{})
	agent.replaceSkillState(nil, nil, []skilldef.Diagnostic{{
		Path:   "/workspace/.agents/skills/deploy/SKILL.md",
		Reason: "missing required description\x1b]52;c;secret\a",
	}}, "/workspace")

	out, err := agent.HandleSlashCommand(t.Context(), "deploy", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Skill /deploy is unavailable", "missing required description", "/skills reload"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q does not contain %q", out, want)
		}
	}
	if strings.ContainsAny(out, "\x1b\a") {
		t.Fatalf("diagnostic emitted terminal control characters: %q", out)
	}
}

func TestHandleEffort(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "m"})

	out, err := handleEffort(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Current effort: high") || !strings.Contains(out, "/effort <low|medium|high|xhigh|max>") {
		t.Errorf("bare /effort should report the default level and every level, got: %s", out)
	}

	out, err = handleEffort(t.Context(), agent, "MAX")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Effort set to max") {
		t.Errorf("got: %s", out)
	}
	if agent.Effort() != "max" {
		t.Errorf("agent effort = %q, want max", agent.Effort())
	}
	if got := settings.LoadCode().Effort; got != "max" {
		t.Errorf("persisted effort = %q, want max", got)
	}

	// The names piko took before it had its own scale still work.
	for name, want := range map[string]string{"none": "low", "minimal": "low", "default": "high"} {
		agent.SetEffort("max")
		out, err = handleEffort(t.Context(), agent, name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "Effort set to "+want) || agent.Effort() != want {
			t.Errorf("/effort %s: effort %q, got: %s", name, agent.Effort(), out)
		}
	}

	out, err = handleEffort(t.Context(), agent, "turbo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Invalid effort level") {
		t.Errorf("got: %s", out)
	}
}

func TestHandleAutoCompact(t *testing.T) {
	setTestHome(t)
	if description := SlashCommands()["autocompact"].Description; !strings.Contains(description, "global") {
		t.Errorf("autocompact description should identify the setting as global, got: %s", description)
	}
	agent := NewAgent(AgentConfig{Model: "m"})
	agent.modelMetadataLoaded = true
	agent.apiContextWindow = 1_000_000

	out, err := handleAutoCompact(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Auto-compact window: auto\n") {
		t.Errorf("bare /autocompact should report auto, got: %s", out)
	}
	for _, want := range []string{"global setting", "across models and future sessions", "new subagents inherit changes"} {
		if !strings.Contains(out, want) {
			t.Errorf("bare /autocompact should explain %q, got: %s", want, out)
		}
	}

	out, err = handleAutoCompact(t.Context(), agent, "200k")
	if err != nil {
		t.Fatal(err)
	}
	if out != "Auto-compact window set to 200.0K tokens" {
		t.Errorf("got: %s", out)
	}
	if got := agent.AutoCompactWindow(); got != 200_000 {
		t.Errorf("agent cap = %d, want 200000", got)
	}
	if got := settings.LoadCode().AutoCompactWindow; got != 200_000 {
		t.Errorf("persisted cap = %d, want 200000", got)
	}

	out, err = handleAutoCompact(t.Context(), agent, "2m")
	if err != nil {
		t.Fatal(err)
	}
	if out != "Auto-compact window set to 2.0M tokens (capped to model limit of 1.0M)" {
		t.Errorf("got: %s", out)
	}
	out, err = handleAutoCompact(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Auto-compact window: 2.0M tokens (from settings) · capped to 1.0M by model\n") {
		t.Errorf("bare /autocompact should show the model cap, got: %s", out)
	}

	out, err = handleAutoCompact(t.Context(), agent, "10k")
	if err != nil {
		t.Fatal(err)
	}
	if out != "Auto-compact window set to 28.0K tokens" {
		t.Errorf("a cap below the compaction floor should clamp up, got: %s", out)
	}

	out, err = handleAutoCompact(t.Context(), agent, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if out != "Auto-compact window set to auto" {
		t.Errorf("got: %s", out)
	}
	if got := agent.AutoCompactWindow(); got != 0 {
		t.Errorf("agent cap = %d, want 0", got)
	}
	if got := settings.LoadCode().AutoCompactWindow; got != 0 {
		t.Errorf("persisted cap = %d, want 0", got)
	}

	out, err = handleAutoCompact(t.Context(), agent, "lots")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Couldn't parse 'lots'.") {
		t.Errorf("got: %s", out)
	}

	unknown := NewAgent(AgentConfig{Model: "m"})
	unknown.modelMetadataLoaded = true
	out, err = handleAutoCompact(t.Context(), unknown, "500k")
	if err != nil {
		t.Fatal(err)
	}
	if out != "Auto-compact window set to 500.0K tokens" {
		t.Errorf("an unknown window is a guess, not a model limit, got: %s", out)
	}
	out, err = handleAutoCompact(t.Context(), unknown, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Auto-compact window: 500.0K tokens (from settings)\n") {
		t.Errorf("got: %s", out)
	}
}

func TestHandleEffortSaysWhatTheModelRunsALevelAs(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "org:prov/model-a"})
	agent.SetModelCatalog([]parallelworks.ModelEntry{
		{ID: "org:prov/model-a", ReasoningEfforts: []string{"low", "medium", "high"}},
		{ID: "org:prov/fixed", ReasoningEfforts: []string{"none"}},
	})

	out, err := handleEffort(t.Context(), agent, "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Effort set to xhigh, which this model runs as high") || agent.Effort() != "xhigh" {
		t.Errorf("a level the model lacks must be kept and its nearest named, got %q: %s", agent.Effort(), out)
	}
	if level, active := agent.EffectiveEffort(); level != "high" || !active {
		t.Errorf("effective effort = (%q, %v), want (high, true)", level, active)
	}

	out, err = handleEffort(t.Context(), agent, "medium")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out, "Effort set to medium") {
		t.Errorf("a level the model takes needs no note, got: %s", out)
	}

	agent.SetModel("org:prov/fixed")
	out, err = handleEffort(t.Context(), agent, "max")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Effort set to max, though this model has no effort levels") || agent.requestEffort() != "" {
		t.Errorf("a model with no levels must be sent none, sends %q: %s", agent.requestEffort(), out)
	}

	// A model without capability data gets the level as picked.
	agent.SetModel("org:prov/mystery")
	out, err = handleEffort(t.Context(), agent, "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out, "Effort set to xhigh") || agent.requestEffort() != "xhigh" {
		t.Errorf("unknown model must get the level as picked, sends %q: %s", agent.requestEffort(), out)
	}
}

func TestEffectiveEffort(t *testing.T) {
	agent := NewAgent(AgentConfig{Model: "m", Effort: "max"})
	if level, active := agent.EffectiveEffort(); level != "max" || !active {
		t.Fatalf("configured effort = (%q, %v), want (max, true)", level, active)
	}

	agent.recordAppliedEffort("xhigh")
	if level, active := agent.EffectiveEffort(); level != "xhigh" || !active {
		t.Fatalf("translated effort = (%q, %v), want (xhigh, true)", level, active)
	}

	agent.recordAppliedEffort("")
	if level, active := agent.EffectiveEffort(); level != "max" || !active {
		t.Fatalf("a turn without a report must clear the applied level, got (%q, %v)", level, active)
	}

	agent.recordAppliedEffort("dropped:model-effort-unsupported")
	if level, active := agent.EffectiveEffort(); level != "max" || active {
		t.Fatalf("gateway-dropped effort = (%q, %v), want (max, false)", level, active)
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
	if level, active := agent.EffectiveEffort(); level != serverapi.DefaultEffort || !active {
		t.Fatalf("an unset effort = (%q, %v), want the default level", level, active)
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

func TestUsageSaysWhenTheProviderReportsNone(t *testing.T) {
	agent := NewAgent(AgentConfig{Model: "bob:custom/gpt-5.6-sol"})
	agent.SetModelCatalog([]parallelworks.ModelEntry{{ID: "bob:custom/gpt-5.6-sol"}})
	out, err := agent.HandleSlashCommand(t.Context(), "usage", "")
	if err != nil || out != "This model's provider doesn't report usage." {
		t.Errorf("/usage = %q, %v; want it to say the provider reports none", out, err)
	}
	ctx, answer := withCommandAnswer(t.Context())
	if _, err := agent.HandleSlashCommand(ctx, "usage", ""); err != nil || answer.Usage == nil || answer.Usage.Provider != "" || len(answer.Usage.Limits) != 0 {
		t.Errorf("/usage's answer = %+v, %v; want usage as data with no provider and no limits", answer.Usage, err)
	}
}

func TestStatusAndCostAnswerWithWhatTheyPrintAsData(t *testing.T) {
	rig := newClientTestRig(t)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/model", PermissionMode: "accept-edits"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	ls.agent.usage.AddUsage("o:p/model", &parallelworks.Usage{PromptTokens: 1_200, CompletionTokens: 300})
	conn := newDaemonConn(rig.dial)

	status, err := conn.command(t.Context(), ls.id, "status", "")
	require.NoError(t, err)
	require.NotNil(t, status.Status)
	assert.Equal(t, fspath.Canonicalize(rig.ws), status.Status.Workspace)
	assert.Equal(t, ls.id, status.Status.Session)
	assert.Equal(t, "o:p/model", status.Status.Model)
	assert.Equal(t, "accept-edits", status.Status.PermissionMode)
	assert.Equal(t, int64(1_200), status.Status.Usage.InputTokens)
	assert.Equal(t, describeShellSandbox(status.Status.Sandbox), status.ShellSandboxDefault)
	assert.Equal(t, formatStatus(*status.Status), status.Output, "the output prints the data")

	cost, err := conn.command(t.Context(), ls.id, "cost", "")
	require.NoError(t, err)
	require.Equal(t, &status.Status.Usage, cost.Cost)
	assert.Equal(t, usageSummary(*cost.Cost), cost.Output, "the output prints the data")
}

func TestStatusSaysHowTheModelRunsTheEffort(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Model: "org:prov/model-a"})
	agent.SetModelCatalog([]parallelworks.ModelEntry{
		{ID: "org:prov/model-a", ReasoningEfforts: []string{"low", "medium", "high"}},
		{ID: "org:prov/fixed", ReasoningEfforts: []string{"none"}},
	})
	effortLine := func() string {
		for line := range strings.Lines(formatStatus(statusReport(t.Context(), agent))) {
			if strings.HasPrefix(line, "Effort:") {
				return line
			}
		}
		return ""
	}

	agent.SetEffort("high")
	assert.Equal(t, "Effort:      high\n", effortLine())
	agent.SetEffort("xhigh")
	assert.Equal(t, "Effort:      xhigh (applied as high)\n", effortLine())
	agent.setEffortDropped()
	assert.Equal(t, "Effort:      xhigh (not applied by this model)\n", effortLine(), "a level the gateway dropped")
	agent.SetModel("org:prov/fixed")
	assert.Equal(t, "Effort:      xhigh (not applied by this model)\n", effortLine(), "a model that takes none of piko's levels")
}

func TestEffectiveAllocationFollowsModel(t *testing.T) {
	const bedrock = "grace:testbedrock/us.openai.gpt-6-astra"
	agent := NewAgent(AgentConfig{Model: bedrock, Allocation: "team-alloc"})
	agent.SetModelCatalog([]parallelworks.ModelEntry{
		{ID: bedrock, ProviderOwner: new("grace"), ProviderName: new("testbedrock"), Allocation: new("provider-alloc")},
		{ID: "org:openai/gpt-5"},
	})

	if got := agent.EffectiveAllocation(); got != "provider-alloc" {
		t.Fatalf("user-owned model allocation = %q, want the provider's provider-alloc", got)
	}
	if got := agent.Allocation(); got != "team-alloc" {
		t.Fatalf("the saved org allocation must survive, got %q", got)
	}
	if _, err := handleAllocation(t.Context(), agent, "other"); err == nil {
		t.Fatal("picking an allocation for a user-owned model should be refused")
	}

	agent.SetModel("org:openai/gpt-5")
	if got := agent.EffectiveAllocation(); got != "team-alloc" {
		t.Fatalf("org model allocation = %q, want the saved team-alloc", got)
	}

	agent.SetModel("session:grace:box/llama")
	if got := agent.EffectiveAllocation(); got != "" {
		t.Fatalf("session model allocation = %q, want none", got)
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
	}, reset.Add(-(2*24*time.Hour + 3*time.Hour + 20*time.Minute)))
	golden.RequireEqual(t, out)
}

func TestProviderUsageLimitsAsDataCarryTheirIDAndTheProvidersOwnName(t *testing.T) {
	reset := time.Date(2026, time.July, 19, 12, 30, 0, 0, time.UTC)
	limits := usageLimits(&parallelworks.AiProviderUsage{Limits: []parallelworks.AiProviderUsageLimit{
		{ID: "requests_per_minute", UsedPercent: new(25.5), WindowMinutes: new(int64(1)), ResetsAt: &reset},
		{ID: "tokens_per_minute", UsedPercent: new(80.0), WindowMinutes: new(int64(1))},
		{ID: "monthly_credits", Used: new(123.0), Limit: new(1000.0), Unit: new("credits")},
	}}, nil)
	assert.Equal(t, []serverapi.UsageLimit{
		{ID: "requests_per_minute", Name: "Requests per minute", WindowMinutes: 1, UsedPercent: new(25.5), ResetsAt: &reset},
		{ID: "tokens_per_minute", Name: "Tokens per minute", WindowMinutes: 1, UsedPercent: new(80.0)},
		{ID: "monthly_credits", Name: "Monthly credits", Used: new(123.0), Limit: new(1000.0), Unit: "credits"},
	}, limits)
}

func newScopedPermissionsAgent(t *testing.T, project, local []string) *Agent {
	t.Helper()
	setTestHome(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	ws := t.TempDir()
	for name, rules := range map[string][]string{"settings.json": project, "settings.local.json": local} {
		if len(rules) == 0 {
			continue
		}
		body, err := json.Marshal(map[string]any{"permissions": map[string]any{"allow": rules}})
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(ws, ".agents", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	return NewAgent(AgentConfig{
		Mode:      permissions.ModeAcceptEdits,
		Workspace: ws,
		Rules:     append(config.Now(ws).PermissionRules(), permissions.Rule{Raw: "Bash(git status:*)", Source: permissions.SourceCLI, Kind: permissions.KindAllow}),
	})
}

// Two numbered lines for one rule would let remove-by-number silently take the other.
func TestHandlePermissionsListsEachRuleOnce(t *testing.T) {
	agent := newScopedPermissionsAgent(t,
		[]string{"Bash(curl:*)", "Bash(shared:*)"},
		[]string{"Bash(shared:*)", "Bash(make:*)"})
	// An add lands at the end of the engine's list, so grouping must not trust read order.
	if err := agent.AddPermissionRule(t.Context(), permissions.KindAllow, "Bash(ls:*)", permissions.SourceUser); err != nil {
		t.Fatal(err)
	}

	out, err := handlePermissions(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	var headers []string
	for line := range strings.SplitSeq(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "Allow rules from "); ok {
			scope, _, _ := strings.Cut(rest, " (")
			headers = append(headers, scope)
		}
	}
	if want := []string{"user", "project", "local", "this session"}; !slices.Equal(headers, want) {
		t.Errorf("one header per scope in order: got %v, want %v\n%s", headers, want, out)
	}
	if !strings.Contains(out, " 1. Bash(ls:*)") {
		t.Errorf("the rule added last is the user scope's first, so it is numbered 1:\n%s", out)
	}
	if n := strings.Count(out, "Bash(shared:*)"); n != 1 {
		t.Errorf("a rule in two scopes is listed once, got %d lines:\n%s", n, out)
	}
	if !strings.Contains(out, " 3. Bash(shared:*)  (also in local)") {
		t.Errorf("the listing must name the other scope holding the rule:\n%s", out)
	}

	if out, err = handlePermissions(t.Context(), agent, "remove 3"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Bash(shared:*)") || !strings.Contains(out, "settings.json") || !strings.Contains(out, "settings.local.json") {
		t.Errorf("removing it must name both files it was deleted from: %q", out)
	}
	if got := rawAllowRules(agent); slices.Contains(got, "Bash(shared:*)") {
		t.Errorf("every copy must leave the session: %v", got)
	}
	for _, name := range []string{"settings.json", "settings.local.json"} {
		if got := fileAllowRules(t, settings.ProjectSettingsPath(agent.workspace, name)); slices.Contains(got, "Bash(shared:*)") {
			t.Errorf("%s still holds the rule: %v", name, got)
		}
	}
}

// The Permissions panel deletes by rule text, so a rule in two files is one entry naming both.
func TestPermissionRulesListEachRuleWithItsScopes(t *testing.T) {
	agent := newScopedPermissionsAgent(t, []string{"Bash(shared:*)"}, []string{"Bash(shared:*)", "Bash(make:*)"})

	got := permissionRules(agent)
	wantRules := []serverapi.PermissionRule{
		{Rule: "Bash(shared:*)", Scopes: []string{"project", "local"}},
		{Rule: "Bash(make:*)", Scopes: []string{"local"}},
		{Rule: "Bash(git status:*)", Scopes: []string{"cli"}},
	}
	if !slices.EqualFunc(got.Rules, wantRules, func(a, b serverapi.PermissionRule) bool {
		return a.Rule == b.Rule && slices.Equal(a.Scopes, b.Scopes)
	}) {
		t.Errorf("rules = %+v, want %+v", got.Rules, wantRules)
	}
	wantScopes := []serverapi.PermissionScope{
		{Scope: "user", Path: config.UserSettingsLabel()},
		{Scope: "project", Path: settings.ProjectSettingsPath(agent.workspace, "settings.json")},
		{Scope: "local", Path: settings.ProjectSettingsPath(agent.workspace, "settings.local.json")},
	}
	if !slices.Equal(got.Scopes, wantScopes) {
		t.Errorf("scopes = %+v, want %+v", got.Scopes, wantScopes)
	}
}

// Adding a user rule saves code.json, so the panel names it even while an older file still holds the rules.
func TestPermissionRulesNameCodeJSONWhileAnOlderFileStandsIn(t *testing.T) {
	home := setTestHome(t)
	testhome.WriteJSON(t, filepath.Join(home, ".config", "agents", "settings.json"), map[string]any{"permissions": map[string]any{"allow": []string{"Bash(make:*)"}}})
	agent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})

	want := serverapi.PermissionScope{Scope: "user", Path: filepath.Join(home, ".config", "pw", "code.json")}
	if got := permissionRules(agent).Scopes; len(got) == 0 || got[0] != want {
		t.Errorf("scopes = %+v, want %+v first", got, want)
	}
}

// A subagent window would label rules against the child's workspace and answer as though it persisted.
func TestHandlePermissionsFromASubagentUsesTheSession(t *testing.T) {
	root := newScopedPermissionsAgent(t, []string{"Bash(curl:*)"}, nil)
	child := root.newChildAgent(root, childSpec{
		taskId:    "task-1",
		model:     "o:p/m",
		workspace: filepath.Join(t.TempDir(), "worktree"),
		mode:      root.engine.Mode(),
	})

	out, err := handlePermissions(t.Context(), child, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, filepath.Join(root.workspace, ".agents", "settings.json")) {
		t.Errorf("the listing must name the session's settings file:\n%s", out)
	}
	if strings.Contains(out, child.workspace) {
		t.Errorf("a child's workspace holds no settings of its own:\n%s", out)
	}

	if out, err = handlePermissions(t.Context(), child, "add Bash(ls:*)"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Added") {
		t.Fatalf("unexpected add output: %q", out)
	}
	if saved := fileAllowRules(t, settings.ProjectSettingsPath(root.workspace, "settings.local.json")); !slices.Contains(saved, "Bash(ls:*)") {
		t.Errorf("an add that reports success must have persisted to the session's workspace: %v", saved)
	}
	if _, err := os.Lstat(settings.ProjectSettingsPath(child.workspace, "settings.local.json")); err == nil {
		t.Error("the child's workspace must not gain a settings file")
	}
	if got := rawAllowRules(root); !slices.Contains(got, "Bash(ls:*)") {
		t.Errorf("the session should hold the rule: %v", got)
	}

	// Skill grants have no parent; listing the root's would hide the ones suppressing this child's confirms.
	child.engine.AddSkillAllowedTools([]string{"Bash(pytest:*)"})
	out, err = handlePermissions(t.Context(), child, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Bash(pytest:*)") {
		t.Errorf("a child's own skill grants must still be listed:\n%s", out)
	}
}

// A project copy of a local rule is what a team commit wants; a second copy in the same file is a plain no-op.
func TestHandlePermissionsAddKeepsACopyPerScope(t *testing.T) {
	agent := newScopedPermissionsAgent(t, nil, []string{"Bash(curl:*)"})
	if _, err := handlePermissions(t.Context(), agent, "add project Bash(curl:*)"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"settings.json", "settings.local.json"} {
		if got := fileAllowRules(t, settings.ProjectSettingsPath(agent.workspace, name)); !slices.Equal(got, []string{"Bash(curl:*)"}) {
			t.Errorf("%s = %v, want the rule", name, got)
		}
	}
	for _, source := range []permissions.RuleSource{permissions.SourceProject, permissions.SourceLocal} {
		if !slices.Contains(agent.PermissionRules(), permissions.Rule{Raw: "Bash(curl:*)", Source: source, Kind: permissions.KindAllow}) {
			t.Errorf("the session lacks the %s copy: %v", source, agent.PermissionRules())
		}
	}
	out, err := handlePermissions(t.Context(), agent, "add project Bash(curl:*)")
	if err != nil || !strings.HasPrefix(out, "Added allow rule to project (") {
		t.Errorf("re-adding to the same file reads as a plain add: %q, %v", out, err)
	}
	if got := fileAllowRules(t, settings.ProjectSettingsPath(agent.workspace, "settings.json")); !slices.Equal(got, []string{"Bash(curl:*)"}) {
		t.Errorf("the file must hold one copy: %v", got)
	}
	if n := len(slices.DeleteFunc(agent.PermissionRules(), func(r permissions.Rule) bool { return r.Raw != "Bash(curl:*)" })); n != 2 {
		t.Errorf("the session must hold one copy per scope, got %d", n)
	}
}

// A remove that leaves a copy in some file says a rule is gone when it is not.
func TestHandlePermissionsRemovalDeletesEveryCopy(t *testing.T) {
	agent := newScopedPermissionsAgent(t, []string{"Bash(both:*)", "Bash(curl:*)"}, nil)
	if err := agent.AddPermissionRule(t.Context(), permissions.KindAllow, "Bash(both:*)", permissions.SourceUser); err != nil {
		t.Fatal(err)
	}

	out, err := handlePermissions(t.Context(), agent, "remove Bash(both:*)")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Removed allow rule: Bash(both:*)") || !strings.Contains(out, "user (") || !strings.Contains(out, "project (") {
		t.Errorf("the message must name both files: %q", out)
	}
	if saved := settings.LoadCode().Rules("allow"); slices.Contains(saved, "Bash(both:*)") {
		t.Errorf("the user copy should be gone from disk: %v", saved)
	}
	if saved := fileAllowRules(t, settings.ProjectSettingsPath(agent.workspace, "settings.json")); !slices.Equal(saved, []string{"Bash(curl:*)"}) {
		t.Errorf("the project file should keep only the other rule: %v", saved)
	}
	if !settings.LoadCode().WorkspaceTrusted(agent.workspace) {
		t.Error("piko's own edit must not expire the workspace approval")
	}

	if out, err = handlePermissions(t.Context(), agent, "remove Bash(git status:*)"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Removed allow rule: Bash(git status:*)") || !strings.Contains(out, "this session only") {
		t.Errorf("a flag rule needs the flag again, not an edit: %q", out)
	}
}

// A file that refuses the delete keeps its copy, or the session claims a removal the next one undoes.
func TestRemoveAllowedRuleKeepsTheCopyAFileRefused(t *testing.T) {
	agent := newScopedPermissionsAgent(t, []string{"Bash(both:*)"}, nil)
	if err := agent.AddPermissionRule(t.Context(), permissions.KindAllow, "Bash(both:*)", permissions.SourceUser); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings.ProjectSettingsPath(agent.workspace, "settings.json"), []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := handlePermissions(t.Context(), agent, "remove Bash(both:*)")
	if err == nil {
		t.Fatal("the malformed project file must surface")
	}
	if !strings.Contains(err.Error(), "already deleted from user (") {
		t.Errorf("the error must name the copy that is gone: %v", err)
	}
	if saved := settings.LoadCode().Rules("allow"); slices.Contains(saved, "Bash(both:*)") {
		t.Errorf("the user copy should be gone from disk: %v", saved)
	}
	got := agent.PermissionRules()
	if !slices.Contains(got, permissions.Rule{Raw: "Bash(both:*)", Source: permissions.SourceProject, Kind: permissions.KindAllow}) ||
		slices.Contains(got, permissions.Rule{Raw: "Bash(both:*)", Source: permissions.SourceUser, Kind: permissions.KindAllow}) {
		t.Errorf("the session must match the files: %v", got)
	}
}

func TestHandlePermissionsRemoveTakesARuleNamedLikeANumberAsItsText(t *testing.T) {
	agent := newScopedPermissionsAgent(t, []string{"Bash(curl:*)", "1"}, nil)
	out, err := handlePermissions(t.Context(), agent, "remove 1")
	if err != nil {
		t.Fatal(err)
	}
	if saved := fileAllowRules(t, settings.ProjectSettingsPath(agent.workspace, "settings.json")); !strings.HasPrefix(out, "Removed allow rule: 1") || !slices.Equal(saved, []string{"Bash(curl:*)"}) {
		t.Errorf("remove 1 = %q and left %v, want the rule named 1 gone and Bash(curl:*), the first listed, kept", out, saved)
	}
}

func TestHandlePermissionsAddIntoUnapprovedWorkspaceSaysSo(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	testhome.WriteJSON(t, settings.ProjectSettingsPath(agent.workspace, "settings.json"), map[string]any{"permissionMode": "bypass-permissions"})

	out, err := handlePermissions(t.Context(), agent, "add Bash(go test:*)")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "not approved yet") {
		t.Errorf("the add must say the rule waits on the launch prompt: %q", out)
	}
	if settings.LoadCode().WorkspaceTrustDecided(agent.workspace) {
		t.Error("piko's write must not approve a file the user never saw")
	}
	if got := config.Now(agent.workspace).PermissionRules(); len(got) != 0 {
		t.Errorf("an unapproved workspace's rules must not load: %v", got)
	}
}

func TestHandlePermissionsListAddRemove(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	localFile := settings.ProjectSettingsPath(agent.workspace, "settings.local.json")

	out, err := handlePermissions(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Bash(git status:*)") || !strings.Contains(out, "--allowedTools") {
		t.Fatalf("list missing the startup rule or its source:\n%s", out)
	}

	if out, err = handlePermissions(t.Context(), agent, "add Bash(go test:*)"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Added allow rule to local (") || strings.Contains(out, "not approved") {
		t.Fatalf("unexpected add output: %q", out)
	}
	if got := rawAllowRules(agent); !slices.Contains(got, "Bash(go test:*)") {
		t.Fatalf("rule not applied to session: %v", got)
	}
	if !slices.Contains(fileAllowRules(t, localFile), "Bash(go test:*)") || slices.Contains(settings.LoadCode().Rules("allow"), "Bash(go test:*)") {
		t.Fatalf("default add must land in the local file only: local=%v user=%v", fileAllowRules(t, localFile), settings.LoadCode().Rules("allow"))
	}
	if d := agent.engine.Decide("Bash", json.RawMessage(`{"command":"go test ./..."}`)); !d.Allow || d.NeedsConfirm {
		t.Fatalf("added rule does not pre-approve live decisions: %+v", d)
	}

	if out, err = handlePermissions(t.Context(), agent, "add user Bash(go vet:*)"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Added allow rule to user (") || !slices.Contains(settings.LoadCode().Rules("allow"), "Bash(go vet:*)") || slices.Contains(fileAllowRules(t, localFile), "Bash(go vet:*)") {
		t.Fatalf("user-scoped add must land in the user file only: %q local=%v user=%v", out, fileAllowRules(t, localFile), settings.LoadCode().Rules("allow"))
	}

	if out, err = handlePermissions(t.Context(), agent, "add Bash(go test:*)"); err != nil || !strings.HasPrefix(out, "Added allow rule to local (") {
		t.Fatalf("re-adding a rule already in the file reads as a plain add: %q, %v", out, err)
	}
	if got := fileAllowRules(t, localFile); !slices.Equal(got, []string{"Bash(go test:*)"}) {
		t.Fatalf("the file must hold one copy: %v", got)
	}
	if _, err := handlePermissions(t.Context(), agent, "add Bash(broken"); err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("malformed rule not rejected: %v", err)
	}
	if out, _ = handlePermissions(t.Context(), agent, "add user"); out != permissionsUsage {
		t.Fatalf("a scope with no rule must print usage: %q", out)
	}

	// Listed as user, local, then cli, so go vet is 1 and go test is 2.
	if out, err = handlePermissions(t.Context(), agent, "remove 2"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Removed allow rule: Bash(go test:*)") {
		t.Fatalf("unexpected remove-by-number output: %q", out)
	}
	if got := rawAllowRules(agent); slices.Contains(got, "Bash(go test:*)") {
		t.Fatalf("rule still in session after remove: %v", got)
	}
	if saved := fileAllowRules(t, localFile); slices.Contains(saved, "Bash(go test:*)") {
		t.Fatalf("rule still persisted after remove: %v", saved)
	}

	if out, err = handlePermissions(t.Context(), agent, "remove Bash(go vet:*)"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Removed allow rule: Bash(go vet:*)") || slices.Contains(settings.LoadCode().Rules("allow"), "Bash(go vet:*)") {
		t.Fatalf("user rule not removed from the user file: %q %v", out, settings.LoadCode().Rules("allow"))
	}

	if out, _ = handlePermissions(t.Context(), agent, "remove 9"); !strings.Contains(out, "No rule number 9") {
		t.Fatalf("out-of-range number not rejected: %q", out)
	}

	if out, err = handlePermissions(t.Context(), agent, "remove Bash(git status:*)"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "this session only") || len(rawAllowRules(agent)) != 0 {
		t.Fatalf("flag-sourced rule not removed for session, or removal reported as permanent: %q %v", out, rawAllowRules(agent))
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

func TestHandlePermissionsShowsTurnScopedSkillRules(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	agent.engine.AddSkillAllowedTools([]string{"Bash(go test:*)"})
	out, err := handlePermissions(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Skill allow rules (current turn only)") || !strings.Contains(out, "Bash(go test:*)") {
		t.Errorf("effective skill rules were hidden:\n%s", out)
	}
}

func TestHandleSkillsListsSourceAndManagesTrust(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	dir := writeSkill(t, filepath.Join(workspace, ".agents", "skills"), "deploy",
		"---\nname: deploy\ndescription: Deploy the app.\nargument-hint: <env>\nallowed-tools: Bash(git status:*)\n---\nStatus: !`git status`")
	skill := loadSkills(workspace)["deploy"]
	agent := NewAgent(AgentConfig{
		Workspace: workspace, Mode: permissions.ModeAcceptEdits,
		Skills: map[string]skilldef.Skill{"deploy": skill},
		CustomCommands: map[string]skilldef.Command{"deploy": {
			Name: "deploy", Body: "shadowed command", Source: skilldef.SourceUser,
		}},
	})

	out, err := handleSkills(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/deploy <env>", "project", "trust required for shell", "inactive", "user/model", "location: " + dir, "Deploy the app.", "allowed-tools: Bash(git status:*)", "dynamic shell: declared", "Shadows a same-named custom command."} {
		if !strings.Contains(out, want) {
			t.Errorf("skill list missing %q:\n%s", want, out)
		}
	}
	if out, _ = handleSkills(t.Context(), agent, "trust deploy"); !strings.Contains(out, "Trusted skill") {
		t.Fatalf("trust failed: %q", out)
	}
	if skilldef.SavedTrust()[skilldef.CanonicalDir(dir)] == "" || !agent.skillRuntime.IsTrusted(skill) {
		t.Error("skill trust was not persisted with its bundle hash")
	}
	if out, _ = handleSkills(t.Context(), agent, "untrust deploy"); !strings.Contains(out, "Revoked trust") {
		t.Fatalf("untrust failed: %q", out)
	}
	if _, ok := skilldef.SavedTrust()[skilldef.CanonicalDir(dir)]; ok {
		t.Error("revoked skill trust remained persisted")
	}
}

// A project skill or command that runs shell needs trust until /skills trust saves it; a personal one has it already.
func TestSkillsStatusTracksTrust(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	writeSkill(t, filepath.Join(workspace, ".agents", "skills"), "deploy", "---\ndescription: Deploy.\n---\nStatus: !`git status`")
	cmdPath := filepath.Join(workspace, ".agents", "commands", "setup.md")
	agent := NewAgent(AgentConfig{
		Workspace: workspace, Mode: permissions.ModeAcceptEdits,
		Skills: loadSkills(workspace),
		CustomCommands: map[string]skilldef.Command{
			"setup": {Name: "setup", Body: "Run !`ls`", Path: cmdPath, Source: skilldef.SourceProject, ContentHash: "abc"},
			"mine":  {Name: "mine", Body: "Run !`pwd`", Source: skilldef.SourceUser},
		},
	})
	trust := func() map[string]serverapi.SkillTrust {
		got := map[string]serverapi.SkillTrust{}
		for _, s := range agent.SkillsStatus().Skills {
			if s.Name == "deploy" || s.Command {
				got[s.Name] = s.Trust
			}
		}
		return got
	}
	if got := trust(); got["deploy"] != serverapi.SkillTrustRequired || got["setup"] != serverapi.SkillTrustRequired || got["mine"] != serverapi.SkillTrustImplicit {
		t.Fatalf("before trusting: %v", got)
	}
	for _, name := range []string{"deploy", "setup"} {
		if out, _ := handleSkills(t.Context(), agent, "trust "+name); !strings.Contains(out, "Trusted") {
			t.Fatalf("trust %s: %q", name, out)
		}
	}
	if got := trust(); got["deploy"] != serverapi.SkillTrustSaved || got["setup"] != serverapi.SkillTrustSaved {
		t.Fatalf("after trusting: %v", got)
	}
}

// /skills reload re-discovers from disk: new skills appear in the map, tool
// enum, and system prompt; removed skills disappear.
func TestHandleSkillsReload(t *testing.T) {
	setTestHome(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	ws := t.TempDir()
	root := filepath.Join(ws, ".agents", "skills")
	writeSkill(t, root, "original", "---\ndescription: original skill\n---\nbody")

	skills, diags := skilldef.Load(ws)
	agent := NewAgent(AgentConfig{
		Workspace: ws, DefsWorkspace: ws, Mode: permissions.ModeAcceptEdits,
		Skills: skills, SkillDiagnostics: diags,
	})
	agent.SetSystemPrompt(buildSystemPrompt(t.Context(), collectInstructionFiles(t.Context(), ws), ws, permissions.ModeAcceptEdits, "", agent.Tools(), agent.skillsSnapshot(), false))

	writeSkill(t, root, "added", "---\ndescription: added later\n---\nbody")
	if err := os.RemoveAll(filepath.Join(root, "original")); err != nil {
		t.Fatal(err)
	}
	out, err := handleSkills(t.Context(), agent, "reload")
	if err != nil {
		t.Fatal(err)
	}
	wantReloaded := fmt.Sprintf("Reloaded %d skill(s)", len(builtinskills.Skills())+1)
	if !strings.Contains(out, wantReloaded) {
		t.Errorf("reload summary = %q, want %q", out, wantReloaded)
	}
	reloadedSkills := agent.skillsSnapshot()
	if _, ok := reloadedSkills["added"]; !ok {
		t.Error("added skill not discovered by reload")
	}
	if _, ok := reloadedSkills["original"]; ok {
		t.Error("removed skill still loaded after reload")
	}
	names := modelInvocableSkillNames(reloadedSkills)
	wantNames := slices.Sorted(maps.Keys(builtinskills.Skills()))
	wantNames = slices.Sorted(slices.Values(append(wantNames, "added")))
	if !slices.Equal(names, wantNames) {
		t.Errorf("tool enum after reload = %v, want %v", names, wantNames)
	}
	if sys := chatcontent.Text(agent.Messages()[0].Content); !strings.Contains(sys, "added") || strings.Contains(sys, "original") {
		t.Errorf("system prompt not rebuilt after reload:\n%s", sys)
	}
}

func TestHandleSkillsDisablePersistsAndClosesEveryInvocationPath(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	dir := writeSkill(t, filepath.Join(ws, ".agents", "skills"), "deploy",
		"---\nname: deploy\ndescription: Deploy the app.\n---\nDeploy")
	skill := loadSkills(ws)["deploy"]
	agent := NewAgent(AgentConfig{
		Workspace: ws, DefsWorkspace: ws, Mode: permissions.ModeAcceptEdits,
		Skills: map[string]skilldef.Skill{"deploy": skill},
		CustomCommands: map[string]skilldef.Command{
			"deploy": {Name: "deploy", Body: "shadowed"},
		},
	})
	agent.skillRuntime.Activate("deploy", "active prompt", dir, false)

	out, err := handleSkills(t.Context(), agent, "disable deploy")
	if err != nil || !strings.Contains(out, "Disabled skill /deploy") {
		t.Fatalf("disable = %q, %v", out, err)
	}
	disabled := agent.skillsSnapshot()["deploy"]
	if !disabled.Disabled || agent.skillRuntime.IsActive("deploy") {
		t.Fatalf("disabled skill state = %+v, active=%v", disabled, agent.skillRuntime.IsActive("deploy"))
	}
	if slices.Contains(modelInvocableSkillNames(agent.skillsSnapshot()), "deploy") {
		t.Error("disabled skill remained model-invocable")
	}
	if slices.ContainsFunc(agent.PaletteCommands(), func(c serverapi.SlashCommand) bool { return c.Name == "deploy" }) {
		t.Error("disabled skill or its shadowed command remained in the palette")
	}
	if !agent.HasSlashPrompt("deploy") {
		t.Error("manual disabled invocation was not retained for an actionable diagnostic")
	}
	if err := agent.ValidateSlashPrompt("deploy", "prod"); err == nil || !strings.Contains(err.Error(), "/skills enable deploy") {
		t.Fatalf("disabled manual invocation error = %v", err)
	}
	if _, ok := agent.ResolveSkill(t.Context(), "deploy", "prod"); ok {
		t.Error("disabled skill resolved explicitly")
	}
	if _, ok := agent.ResolveCustomCommand(t.Context(), "deploy", "prod"); ok {
		t.Error("disabling a collision exposed the lower-precedence custom command")
	}
	saved := settings.LoadCode().DisabledSkills
	if len(saved) != 1 || saved[0].Name != "deploy" || skilldef.CanonicalDir(saved[0].Directory) != skill.ResourceRoot() {
		t.Fatalf("persisted disabled skills = %+v", saved)
	}

	if _, err := handleSkills(t.Context(), agent, "reload"); err != nil {
		t.Fatal(err)
	}
	if !agent.skillsSnapshot()["deploy"].Disabled {
		t.Error("reload forgot persisted disabled state")
	}
	out, err = handleSkills(t.Context(), agent, "enable deploy")
	if err != nil || !strings.Contains(out, "Enabled skill /deploy") {
		t.Fatalf("enable = %q, %v", out, err)
	}
	if agent.skillsSnapshot()["deploy"].Disabled || len(settings.LoadCode().DisabledSkills) != 0 {
		t.Error("enable did not clear runtime and persisted disabled state")
	}
	if !slices.ContainsFunc(agent.PaletteCommands(), func(c serverapi.SlashCommand) bool { return c.Name == "deploy" }) {
		t.Error("enabled skill did not return to the palette")
	}
}

func TestHandleSkillsCanDisableBuiltInNameCollision(t *testing.T) {
	setTestHome(t)
	skill := skilldef.Skill{
		Name: "clear", Description: "Collides with the built-in.", UserInvocable: true,
		Dir: t.TempDir(), ResourceDir: t.TempDir(), ContentHash: "hash", Source: skilldef.SourceUser,
	}
	agent := NewAgent(AgentConfig{Skills: map[string]skilldef.Skill{skill.Name: skill}})
	out, err := handleSkills(t.Context(), agent, "disable clear")
	if err != nil || !strings.Contains(out, "Disabled skill /clear") {
		t.Fatalf("disable reserved collision = %q, %v", out, err)
	}
	if !agent.skillsSnapshot()["clear"].Disabled {
		t.Error("reserved-name skill was not disabled")
	}
	if !slices.ContainsFunc(agent.PaletteCommands(), func(c serverapi.SlashCommand) bool {
		return c.Name == "clear" && c.Description == SlashCommands()["clear"].Description
	}) {
		t.Error("disabling the colliding skill must leave the built-in /clear entry")
	}
}

func TestValidateSlashPromptReportsActiveSkillLimit(t *testing.T) {
	skill := skilldef.Skill{Name: "deploy", Description: "Deploy.", UserInvocable: true, Source: skilldef.SourceUser}
	agent := NewAgent(AgentConfig{Skills: map[string]skilldef.Skill{skill.Name: skill}})
	for i := range maxActiveSkillPrompts {
		agent.skillRuntime.Activate(fmt.Sprintf("active-%02d", i), "prompt", "", false)
	}
	err := agent.ValidateSlashPrompt("deploy", "")
	if err == nil || !strings.Contains(err.Error(), "run /clear or disable") {
		t.Fatalf("capacity validation error = %v", err)
	}
}

func TestSkillDisablePropagatesToLiveSubagents(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeSkill(t, filepath.Join(ws, ".agents", "skills"), "deploy",
		"---\nname: deploy\ndescription: Deploy the app.\n---\nDeploy")
	skill := loadSkills(ws)["deploy"]
	root := NewAgent(AgentConfig{
		Workspace: ws, DefsWorkspace: ws, Mode: permissions.ModeAcceptEdits,
		Skills: map[string]skilldef.Skill{skill.Name: skill},
	})
	child := NewAgent(AgentConfig{
		Workspace: ws, DefsWorkspace: ws, Mode: permissions.ModeAcceptEdits,
		Skills: map[string]skilldef.Skill{skill.Name: skill},
	})
	child.parentRoot = root
	root.subagents = map[string]*Agent{"task-1": child}
	child.skillRuntime.activate(skilldef.Activation{
		Name: skill.Name, Prompt: "child instructions", Marker: "activation-child",
		Dir: skill.ResourceRoot(), ContentHash: skill.ContentHash, Source: skill.Source,
	}, false, false)

	if _, err := root.SetSkillDisabled(t.Context(), skill.Name, true); err != nil {
		t.Fatal(err)
	}
	if !child.skillsSnapshot()[skill.Name].Disabled {
		t.Error("live child retained the enabled skill")
	}
	if child.skillRuntime.IsActive(skill.Name) {
		t.Error("live child retained an active disabled skill")
	}
	if slices.Contains(modelInvocableSkillNames(child.skillsSnapshot()), skill.Name) {
		t.Error("live child's model catalog retained the disabled skill")
	}
	if slices.ContainsFunc(child.PaletteCommands(), func(c serverapi.SlashCommand) bool { return c.Name == skill.Name }) {
		t.Error("live child's palette retained the disabled skill")
	}
}

func TestHandleSkillsRejectsMutationWhileAnyAgentTurnRuns(t *testing.T) {
	setTestHome(t)
	skill := skilldef.Skill{
		Name: "deploy", Description: "Deploy the app.", UserInvocable: true,
		Dir: t.TempDir(), ResourceDir: t.TempDir(), ContentHash: "hash", Source: skilldef.SourceUser,
	}
	root := NewAgent(AgentConfig{Skills: map[string]skilldef.Skill{skill.Name: skill}})
	child := NewAgent(AgentConfig{Skills: map[string]skilldef.Skill{skill.Name: skill}})
	child.parentRoot = root
	root.subagents = map[string]*Agent{"task-1": child}
	_, finishChildTurn := child.beginTurn()

	out, err := handleSkills(t.Context(), root, "disable deploy")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "wait for every agent to finish") {
		t.Fatalf("busy mutation result = %q", out)
	}
	if root.skillsSnapshot()[skill.Name].Disabled {
		t.Fatal("skill state changed while a child turn was running")
	}
	if root.turnActive() {
		t.Fatal("failed mutation left the root turn slot claimed")
	}

	finishChildTurn()
	out, err = handleSkills(t.Context(), root, "disable deploy")
	if err != nil || !strings.Contains(out, "Disabled skill /deploy") {
		t.Fatalf("idle mutation result = %q, %v", out, err)
	}
}

func TestHandleSkillsListsViewedSubagentActivation(t *testing.T) {
	skill := skilldef.Skill{Name: "deploy", Description: "Deploy.", UserInvocable: true, Source: skilldef.SourceUser}
	root := NewAgent(AgentConfig{Skills: map[string]skilldef.Skill{skill.Name: skill}})
	child := NewAgent(AgentConfig{Skills: map[string]skilldef.Skill{skill.Name: skill}})
	child.parentRoot = root
	root.subagents = map[string]*Agent{"task-1": child}
	child.skillRuntime.Activate(skill.Name, "child prompt", "", false)

	childList, err := handleSkills(t.Context(), child, "")
	if err != nil {
		t.Fatal(err)
	}
	rootList, err := handleSkills(t.Context(), root, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(childList, " · active · ") || !strings.Contains(rootList, " · inactive · ") {
		t.Fatalf("activation status did not follow the viewed agent:\nchild:\n%s\nroot:\n%s", childList, rootList)
	}
}

func TestSkillTrustChangesPropagateToLiveSubagents(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeSkill(t, filepath.Join(ws, ".agents", "skills"), "deploy",
		"---\nname: deploy\ndescription: Deploy the app.\nallowed-tools: Bash(git status:*)\n---\nDeploy")
	skill := loadSkills(ws)["deploy"]
	root := NewAgent(AgentConfig{
		Workspace: ws, DefsWorkspace: ws, Mode: permissions.ModeAcceptEdits,
		Skills: map[string]skilldef.Skill{skill.Name: skill},
	})
	child := NewAgent(AgentConfig{
		Workspace: ws, DefsWorkspace: ws, Mode: permissions.ModeAcceptEdits,
		Skills: map[string]skilldef.Skill{skill.Name: skill},
	})
	child.parentRoot = root
	root.subagents = map[string]*Agent{"task-1": child}
	args := json.RawMessage(`{"command":"git status"}`)

	if _, err := root.TrustSkill(t.Context(), skill.Name); err != nil {
		t.Fatal(err)
	}
	if !child.skillRuntime.IsTrusted(skill) {
		t.Fatal("live child did not receive the new skill trust")
	}
	if _, ok := child.ResolveSkill(t.Context(), skill.Name, ""); !ok {
		t.Fatal("trusted skill did not resolve in live child")
	}
	if decision := child.engine.Decide("Bash", args); decision.NeedsConfirm {
		t.Fatalf("trusted child skill did not receive its turn grant: %+v", decision)
	}

	if _, err := root.UntrustSkill(t.Context(), skill.Name); err != nil {
		t.Fatal(err)
	}
	if child.skillRuntime.IsTrusted(skill) {
		t.Fatal("live child retained revoked skill trust")
	}
	if decision := child.engine.Decide("Bash", args); !decision.NeedsConfirm {
		t.Fatalf("live child retained a revoked turn grant: %+v", decision)
	}
}

// A skill past the model-catalog cap must not be labeled "model": the enum
// omits it, so /skills has to report actual model visibility.
func TestHandleSkillsReportsCatalogOmissions(t *testing.T) {
	setTestHome(t)
	skills := map[string]skilldef.Skill{}
	for i := range maxModelInvocableSkills + 1 {
		name := fmt.Sprintf("skill-%03d", i)
		skills[name] = skilldef.Skill{Name: name, Description: "d", UserInvocable: true, Source: skilldef.SourceUser}
	}
	agent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, Skills: skills})

	out, err := handleSkills(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	// Alphabetical truncation: the last name is the omitted one.
	if !strings.Contains(out, fmt.Sprintf("/skill-%03d", maxModelInvocableSkills)) {
		t.Fatalf("over-cap skill missing from listing:\n%s", out)
	}
	if !strings.Contains(out, "model (hidden: over catalog limit)") {
		t.Errorf("over-cap skill not labeled as hidden:\n%s", out)
	}
	if !strings.Contains(out, "1 skill(s) are hidden from the model") {
		t.Errorf("missing catalog-limit summary:\n%s", out)
	}

	last := fmt.Sprintf("skill-%03d", maxModelInvocableSkills)
	modelOnly := skills[last]
	modelOnly.UserInvocable = false
	skills[last] = modelOnly
	agent = NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, Skills: skills})
	out, err = handleSkills(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "1 of them have no /name, so neither you nor the model can run them") {
		t.Errorf("model-only catalog omission lacks an actionable warning:\n%s", out)
	}
}

// Discovery problems surface in /skills so an invalid skill is
// distinguishable from an absent one.
func TestHandleSkillsShowsDiagnostics(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{
		Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits,
		SkillDiagnostics: []skilldef.Diagnostic{{Path: "/ws/.agents/skills/Bad_Name", Reason: "invalid skill name\x1b[2K"}},
	})
	out, err := handleSkills(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Skill problems:") || !strings.Contains(out, "Bad_Name") {
		t.Errorf("diagnostics missing:\n%s", out)
	}
	if strings.Contains(out, "\x1b") {
		t.Error("diagnostic reason leaked a control byte to the terminal")
	}
	if strings.Contains(out, "No skills discovered") {
		t.Error("empty-state message shown despite diagnostics")
	}
}

// /plan is registered for the palette, for reservation, and for Record; running
// it belongs to the session's own route, so the handler only ever answers a
// caller that got past both route guards.
func TestPlanIsARegisteredCommand(t *testing.T) {
	cmd, ok := SlashCommands()["plan"]
	if !ok {
		t.Fatal("/plan is not registered")
	}
	if cmd.Usage != "/plan [open|<description>]" || cmd.Description == "" {
		t.Errorf("/plan registry entry = %+v", cmd)
	}
	if !isReservedSlashName("plan") {
		t.Error("/plan must be reserved so a skill cannot shadow it")
	}
	agent := NewAgent(AgentConfig{Workspace: t.TempDir()})
	if !slices.ContainsFunc(agent.PaletteCommands(), func(c serverapi.SlashCommand) bool {
		return c.Name == "plan"
	}) {
		t.Error("/plan is missing from the command palette")
	}
	if _, err := handlePlan(t.Context(), agent, ""); err == nil || !strings.Contains(err.Error(), "own route") {
		t.Errorf("handlePlan error = %v, want it to name the route", err)
	}
}

func TestHandleSkillsListsBuiltInWithoutAPath(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	skills, diags := skilldef.Load(ws)
	agent := NewAgent(AgentConfig{
		Workspace: ws, DefsWorkspace: ws, Mode: permissions.ModeAcceptEdits,
		Skills: skills, SkillDiagnostics: diags,
	})

	out, err := handleSkills(t.Context(), agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "/activate") || !strings.Contains(out, string(skilldef.SourceBuiltin)) {
		t.Errorf("listing does not show the built-in skill:\n%s", out)
	}
	if !strings.Contains(out, "location: "+skilldef.BuiltInLocation) {
		t.Errorf("listing does not name where the built-in lives:\n%s", out)
	}

	if _, err := handleSkills(t.Context(), agent, "disable activate"); err != nil {
		t.Fatal(err)
	}
	if !agent.skillsSnapshot()["activate"].Disabled {
		t.Fatal("disable did not take effect")
	}
	if _, err := handleSkills(t.Context(), agent, "enable activate"); err != nil {
		t.Fatal(err)
	}
	if agent.skillsSnapshot()["activate"].Disabled {
		t.Error("enable did not take effect")
	}
}

func TestStatusGroupsTheSessionWhatRunsItAndWhatItUsed(t *testing.T) {
	a := NewAgent(AgentConfig{Model: "me:test/model", Workspace: t.TempDir()})
	a.mcpStatus = map[string]*serverapi.MCPServer{
		"alpha": {Name: "alpha", Connected: true},
		"beta":  {Name: "beta", Err: "dial failed"},
		"gamma": {Name: "gamma", Connecting: true},
		"delta": {Name: "delta", Disabled: true},
	}
	out, err := handleStatus(t.Context(), a, "")
	if err != nil {
		t.Fatal(err)
	}
	groups := strings.Split(strings.TrimSpace(out), "\n\n")
	if len(groups) != 3 || !strings.HasPrefix(groups[0], "Version:") || !strings.HasPrefix(groups[1], "Model:") || !strings.HasPrefix(groups[2], "Messages:") {
		t.Fatalf("want the session, its model and its usage in three groups:\n%s", out)
	}
	if !strings.Contains(groups[1], "MCP servers: 1 connected, 1 connecting, 1 disabled, 1 failed · /mcp\n") {
		t.Errorf("want the MCP servers counted by state:\n%s", out)
	}
}

func TestStatusLeavesOutMCPServersWhenNoneAreConfigured(t *testing.T) {
	if out, _ := handleStatus(t.Context(), NewAgent(AgentConfig{Model: "me:test/model", Workspace: t.TempDir()}), ""); strings.Contains(out, "MCP servers") {
		t.Errorf("with no MCP servers configured the row should be left out:\n%s", out)
	}
}

// A child's /mcp lists the main session's servers, so its Status counts those too.
func TestStatusInAChildsWindowCountsTheMainSessionsMCPServers(t *testing.T) {
	root := NewAgent(AgentConfig{Model: "me:test/model", Workspace: t.TempDir()})
	root.mcpStatus = map[string]*serverapi.MCPServer{"alpha": {Name: "alpha", Connected: true}}
	child := NewAgent(AgentConfig{Model: "me:test/model", Workspace: t.TempDir()})
	child.parentRoot = root
	if out, _ := handleStatus(t.Context(), child, ""); !strings.Contains(out, "MCP servers: 1 connected · /mcp\n") {
		t.Errorf("want the main session's MCP servers counted in a child's window:\n%s", out)
	}
}

func TestHandlePermissionsDenyRules(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	user, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	userLabel := "user (" + user + ")"
	for _, c := range []struct{ args, want string }{
		{"add user Bash(ls *)", "Added allow rule to " + userLabel + ": Bash(ls *)"},
		{"add deny user Bash(rm *)", "Added deny rule to " + userLabel + ": Bash(rm *)"},
		{"add deny user WebFetch", "Added deny rule to " + userLabel + ": WebFetch"},
	} {
		if out, err := handlePermissions(t.Context(), agent, c.args); err != nil || out != c.want {
			t.Fatalf("%s = %q, %v; want %q", c.args, out, err, c.want)
		}
	}
	if got := settings.LoadCode().Rules("deny"); !slices.Equal(got, []string{"Bash(rm *)", "WebFetch"}) {
		t.Errorf("saved deny rules = %v", got)
	}
	if d := agent.engine.Decide("Bash", json.RawMessage(`{"command":"rm -rf x"}`)); d.Allow {
		t.Errorf("an added deny rule doesn't refuse live decisions: %+v", d)
	}

	out, _ := handlePermissions(t.Context(), agent, "")
	want := "Allow rules from " + userLabel + ":\n\n   1. Bash(ls *)\n\n" +
		"Allow rules from this session (--allowedTools):\n\n   2. Bash(git status:*)\n\n" +
		"Deny rules from " + userLabel + ":\n\n   1. Bash(rm *)\n   2. WebFetch\n\n" +
		"Working directory: " + agent.cwd() + "\nNo additional working directories.\n\n" + permissionsUsage
	if out != want {
		t.Errorf("listing =\n%s\nwant\n%s", out, want)
	}

	if out, _ := handlePermissions(t.Context(), agent, "remove Bash(rm *)"); out != "Rule not found: Bash(rm *)" {
		t.Errorf("remove without deny reached a deny rule: %q", out)
	}
	if out, _ := handlePermissions(t.Context(), agent, "remove deny 2"); !strings.HasPrefix(out, "Removed deny rule: WebFetch") {
		t.Errorf("remove deny 2 = %q", out)
	}
	if got := settings.LoadCode().Rules("deny"); !slices.Equal(got, []string{"Bash(rm *)"}) {
		t.Errorf("deny rules after remove = %v", got)
	}
	if got := settings.LoadCode().Rules("allow"); !slices.Equal(got, []string{"Bash(ls *)"}) {
		t.Errorf("removing a deny rule touched the allow rules: %v", got)
	}
}

// An allow rule whose whole tool a deny rule takes away can allow nothing, so adding it says so.
func TestHandlePermissionsWarnsOfABlockedAllowRule(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	if _, err := handlePermissions(t.Context(), agent, "add deny user Bash"); err != nil {
		t.Fatal(err)
	}
	user, _ := settings.ReadPath()
	out, err := handlePermissions(t.Context(), agent, "add user Bash(ls *)")
	if want := "Added allow rule to user (" + user + "): Bash(ls *)\n⚠ Warning: Bash(ls *) is blocked\nBlocked by \"Bash\" deny rule (from user (" + user + "))"; err != nil || out != want {
		t.Errorf("add = %q, %v; want %q", out, err, want)
	}
	if out, _ := handlePermissions(t.Context(), agent, "add user ReadFile"); strings.Contains(out, "blocked") {
		t.Errorf("an allow rule no deny rule blocks was warned about: %q", out)
	}
}

// A deny rule that can match no call would refuse nothing, so adding it says so.
func TestHandlePermissionsWarnsOfAnUnenforceableDenyRule(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	user, _ := settings.ReadPath()
	out, err := handlePermissions(t.Context(), agent, "add deny user Read(./.env)")
	if want := "Added deny rule to user (" + user + "): Read(./.env)\n⚠ Warning: Read(./.env) matches no piko tool; did you mean ReadFile?"; err != nil || out != want {
		t.Errorf("add = %q, %v; want %q", out, err, want)
	}
	if out, _ := handlePermissions(t.Context(), agent, "add deny user ReadFile(./.env)"); strings.Contains(out, "Warning") {
		t.Errorf("an enforceable deny rule was warned about: %q", out)
	}
}

// /permissions add ask saves to permissions.ask, applies at once, lists between allow and deny rules and removes by its own number.
func TestHandlePermissionsAskRules(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	user, _ := settings.ReadPath()
	userLabel := "user (" + user + ")"
	if out, err := handlePermissions(t.Context(), agent, "add ask user Bash(git push *)"); err != nil || out != "Added ask rule to "+userLabel+": Bash(git push *)" {
		t.Fatalf("add = %q, %v", out, err)
	}
	if _, err := handlePermissions(t.Context(), agent, "add deny user WebFetch"); err != nil {
		t.Fatal(err)
	}
	if got := settings.LoadCode().Rules("ask"); !slices.Equal(got, []string{"Bash(git push *)"}) {
		t.Errorf("saved ask rules = %v", got)
	}
	if got := settings.LoadCode().Rules("allow"); len(got) != 0 {
		t.Errorf("an ask rule was saved as an allow rule: %v", got)
	}
	if d := agent.engine.Decide("Bash", json.RawMessage(`{"command":"git push"}`)); !d.AskRule {
		t.Errorf("an added ask rule doesn't reach live decisions: %+v", d)
	}
	out, _ := handlePermissions(t.Context(), agent, "")
	want := "Allow rules from this session (--allowedTools):\n\n   1. Bash(git status:*)\n\n" +
		"Ask rules from " + userLabel + ":\n\n   1. Bash(git push *)\n\n" +
		"Deny rules from " + userLabel + ":\n\n   1. WebFetch\n\n" +
		"Working directory: " + agent.cwd() + "\nNo additional working directories.\n\n" + permissionsUsage
	if out != want {
		t.Errorf("listing =\n%s\nwant\n%s", out, want)
	}
	if out, _ := handlePermissions(t.Context(), agent, "remove ask 1"); !strings.HasPrefix(out, "Removed ask rule: Bash(git push *)") {
		t.Errorf("remove ask 1 = %q", out)
	}
	if got := settings.LoadCode().Rules("ask"); len(got) != 0 {
		t.Errorf("ask rules after remove = %v", got)
	}
	if got := settings.LoadCode().Rules("deny"); !slices.Equal(got, []string{"WebFetch"}) {
		t.Errorf("removing an ask rule touched the deny rules: %v", got)
	}
}

// An allow rule whose whole tool an ask rule covers still asks every time, so adding it says so; a deny rule's block is named first.
func TestHandlePermissionsWarnsOfAShadowedAllowRule(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	user, _ := settings.ReadPath()
	for _, args := range []string{"add ask user Bash", "add ask user WebFetch", "add deny user WebFetch"} {
		if _, err := handlePermissions(t.Context(), agent, args); err != nil {
			t.Fatal(err)
		}
	}
	out, err := handlePermissions(t.Context(), agent, "add user Bash(ls *)")
	if want := "Added allow rule to user (" + user + "): Bash(ls *)\n⚠ Warning: Bash(ls *) is shadowed\nShadowed by \"Bash\" ask rule (from user (" + user + "))"; err != nil || out != want {
		t.Errorf("add = %q, %v; want %q", out, err, want)
	}
	if out, _ := handlePermissions(t.Context(), agent, "add user WebFetch(domain:example.com)"); !strings.Contains(out, "is blocked") || strings.Contains(out, "shadowed") {
		t.Errorf("an allow rule a deny rule blocks = %q", out)
	}
}

// An ask rule that can match no call would ask about nothing, so adding it says so.
func TestHandlePermissionsWarnsOfAnUnenforceableAskRule(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	user, _ := settings.ReadPath()
	out, err := handlePermissions(t.Context(), agent, "add ask user Edit(src/**)")
	if want := "Added ask rule to user (" + user + "): Edit(src/**)\n⚠ Warning: Edit(src/**) matches no piko tool; did you mean EditFile?"; err != nil || out != want {
		t.Errorf("add = %q, %v; want %q", out, err, want)
	}
}

// Ask rules apply from a workspace file before its approval, so adding one there makes no session-only caveat.
func TestHandlePermissionsAskInAnUnapprovedWorkspace(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	out, err := handlePermissions(t.Context(), agent, "add ask project Bash(git push *)")
	if err != nil || !strings.HasPrefix(out, "Added ask rule to project (") || strings.Contains(out, "not approved") {
		t.Fatalf("add = %q, %v", out, err)
	}
	if got := config.Now(agent.workspace).PermissionRules(); !slices.Contains(got, permissions.Rule{Raw: "Bash(git push *)", Source: permissions.SourceProject, Kind: permissions.KindAsk}) {
		t.Errorf("the next load lacks the rule: %v", got)
	}
}

// Deny rules apply from a workspace file before its approval, so adding one there makes no session-only caveat.
func TestHandlePermissionsDenyInAnUnapprovedWorkspace(t *testing.T) {
	agent := newPermissionsTestAgent(t)
	out, err := handlePermissions(t.Context(), agent, "add deny project Bash(git push *)")
	if err != nil || !strings.HasPrefix(out, "Added deny rule to project (") || strings.Contains(out, "not approved") {
		t.Fatalf("add = %q, %v", out, err)
	}
	if got := config.Now(agent.workspace).PermissionRules(); !slices.Contains(got, permissions.Rule{Raw: "Bash(git push *)", Source: permissions.SourceProject, Kind: permissions.KindDeny}) {
		t.Errorf("the next load lacks the rule: %v", got)
	}
}

func TestMutatesStandingGrants(t *testing.T) {
	for _, c := range []struct {
		name, args string
		want       bool
	}{
		{"permissions", "", false},
		{"permissions", "add Bash(ls *)", true},
		{"permissions", "add deny WebFetch", true},
		{"permissions", "remove deny 1", true},
		{"permissions", "Remove 1", true},
		{"permissions", "bypass", true},
		{"skills", "", false},
		{"hooks", "trust", true},
		{"add-dir", "", false},
		{"add-dir", "/data/shared", false},
		{"add-dir", "--remember /data/shared", true},
		{"permissions", "remove dir 1", false},
		{"permissions", "remove dir /data/shared", false},
		{"permissions", "remove DIR Bash(ls *)", true},
		{"permissions", "remove dir" + string(rune(0xa0)) + "Bash(ls *)", true},
		{"permissions", "remove deny dir", true},
		{"permissions", "add ask Bash(git push *)", true},
		{"permissions", "remove ask 1", true},
		{"permissions", "remove ask dir", true},
	} {
		if got := mutatesStandingGrants(c.name, c.args); got != c.want {
			t.Errorf("mutatesStandingGrants(%q, %q) = %v, want %v", c.name, c.args, got, c.want)
		}
	}
}

// An ask or deny rule that can match no call says so, as the terminal's panel does.
func TestPermissionRulesSayWhichRulesProtectNothing(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, Rules: []permissions.Rule{
		{Raw: "Read", Source: permissions.SourceUser, Kind: permissions.KindDeny},
		{Raw: "Bash(git push *)", Source: permissions.SourceProject, Kind: permissions.KindAsk},
		{Raw: "Reed", Source: permissions.SourceUser, Kind: permissions.KindAllow},
	}})
	got := map[string]string{}
	for _, r := range permissionRules(agent).Rules {
		got[r.Kind+" "+r.Rule] = r.Unenforceable
	}
	want := map[string]string{
		"deny Read":            permissions.Unenforceable("Read"),
		"ask Bash(git push *)": "",
		"allow Reed":           "",
	}
	if !maps.Equal(got, want) || want["deny Read"] == "" {
		t.Errorf("unenforceable = %v, want %v", got, want)
	}
}

// The panel's rules carry their kind, and an allow rule names the bare deny rule that takes its tool away, else the bare ask rule that asks before it.
func TestPermissionRulesCarryKindAndOverrides(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, Rules: []permissions.Rule{
		{Raw: "Bash(ls *)", Source: permissions.SourceUser, Kind: permissions.KindAllow},
		{Raw: "ReadFile", Source: permissions.SourceCLI, Kind: permissions.KindAllow},
		{Raw: "WebFetch(domain:example.org)", Source: permissions.SourceUser, Kind: permissions.KindAllow},
		{Raw: "Bash", Source: permissions.SourceUser, Kind: permissions.KindDeny},
		{Raw: "WebFetch(domain:example.com)", Source: permissions.SourceLocal, Kind: permissions.KindDeny},
		{Raw: "WebFetch", Source: permissions.SourceProject, Kind: permissions.KindAsk},
		{Raw: "Bash", Source: permissions.SourceProject, Kind: permissions.KindAsk},
	}})
	want := []serverapi.PermissionRule{
		{Rule: "Bash(ls *)", Kind: "allow", Scopes: []string{"user"}, BlockedBy: "Bash"},
		{Rule: "WebFetch(domain:example.org)", Kind: "allow", Scopes: []string{"user"}, ShadowedBy: "WebFetch"},
		{Rule: "ReadFile", Kind: "allow", Scopes: []string{"cli"}},
		{Rule: "WebFetch", Kind: "ask", Scopes: []string{"project"}},
		{Rule: "Bash", Kind: "ask", Scopes: []string{"project"}},
		{Rule: "Bash", Kind: "deny", Scopes: []string{"user"}},
		{Rule: "WebFetch(domain:example.com)", Kind: "deny", Scopes: []string{"local"}},
	}
	if got := permissionRules(agent).Rules; !slices.EqualFunc(got, want, func(a, b serverapi.PermissionRule) bool {
		return a.Rule == b.Rule && a.Kind == b.Kind && a.BlockedBy == b.BlockedBy && a.ShadowedBy == b.ShadowedBy && slices.Equal(a.Scopes, b.Scopes)
	}) {
		t.Errorf("rules = %+v, want %+v", got, want)
	}
}
