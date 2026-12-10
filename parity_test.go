package code

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func TestReadFileRoundTrip(t *testing.T) {
	workspace := t.TempDir()
	fixtureContent := "alpha parity line\nsecond parity line\n"
	if err := os.WriteFile(filepath.Join(workspace, "fixture.txt"), []byte(fixtureContent), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := &ReadFileTool{workspace: workspace}
	args, _ := json.Marshal(readFileArgs{Path: "fixture.txt"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}

	// Result should contain the file content with line numbers.
	if result == "" {
		t.Fatal("empty result")
	}
	if !strings.Contains(result, "alpha parity line") {
		t.Errorf("result should contain 'alpha parity line', got: %s", truncStr(result, 200))
	}
	if !strings.Contains(result, "second parity line") {
		t.Errorf("result should contain 'second parity line', got: %s", truncStr(result, 200))
	}
}

func TestToolCallArgumentsAssembleFromChunks(t *testing.T) {
	// Simulate what happens when tool call arguments arrive in chunks.
	acc := newToolCallAccumulator()

	idx := int64(0)
	id := "call_123"
	funcType := "function"

	// Chunk 1: ID, name, partial args.
	acc.Accumulate(parallelworks.ToolCall{
		Index:    &idx,
		ID:       &id,
		Type:     &funcType,
		Function: parallelworks.FunctionCall{Name: "grep_search", Arguments: `{"pattern":"par`},
	})

	// Chunk 2: more args.
	acc.Accumulate(parallelworks.ToolCall{
		Index:    &idx,
		Function: parallelworks.FunctionCall{Arguments: `ity","path":"fixture.txt"`},
	})

	// Chunk 3: remaining args.
	acc.Accumulate(parallelworks.ToolCall{
		Index:    &idx,
		Function: parallelworks.FunctionCall{Arguments: `,"output_mode":"count"}`},
	})

	calls := acc.Complete()
	if len(calls) != 1 {
		t.Fatalf("expected 1 tool call, got %d", len(calls))
	}
	if calls[0].Function.Name != "grep_search" {
		t.Errorf("name = %q, want grep_search", calls[0].Function.Name)
	}

	// Verify the assembled JSON is valid.
	var args map[string]string
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("assembled args not valid JSON: %v\nargs: %s", err, calls[0].Function.Arguments)
	}
	if args["pattern"] != "parity" {
		t.Errorf("pattern = %q, want 'parity'", args["pattern"])
	}
	if args["path"] != "fixture.txt" {
		t.Errorf("path = %q, want 'fixture.txt'", args["path"])
	}
	if args["output_mode"] != "count" {
		t.Errorf("output_mode = %q, want 'count'", args["output_mode"])
	}
}

func TestWriteFileAllowedInAcceptEdits(t *testing.T) {
	workspace := t.TempDir()

	registry := NewToolRegistry(ToolRegistryConfig{
		Workspace: workspace,
		Engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
	})

	call := parallelworks.ToolCall{
		Function: parallelworks.FunctionCall{
			Name:      "WriteFile",
			Arguments: `{"path":"generated/output.txt","content":"created by mock service\n"}`,
		},
	}

	result, err := registry.Execute(t.Context(), call)
	if err != nil {
		t.Fatal(err)
	}

	// File should exist.
	outPath := filepath.Join(workspace, "generated", "output.txt")
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("file not created: %v", err)
	}
	if string(data) != "created by mock service\n" {
		t.Errorf("file content = %q", string(data))
	}

	// Result should not be an error.
	if strings.Contains(result.Text, "Error") {
		t.Errorf("unexpected error result: %s", result.Text)
	}
}

func TestWriteFileDeniedInReadOnly(t *testing.T) {
	workspace := t.TempDir()

	registry := NewToolRegistry(ToolRegistryConfig{
		Workspace: workspace,
		Engine:    permissions.NewEngine(permissions.ModeReadOnly, nil),
	})

	call := parallelworks.ToolCall{
		Function: parallelworks.FunctionCall{
			Name:      "WriteFile",
			Arguments: `{"path":"generated/denied.txt","content":"should not exist\n"}`,
		},
	}

	result, err := registry.Execute(t.Context(), call)
	if err != nil {
		t.Fatal(err)
	}

	// Result should indicate the tool is denied in read-only mode.
	if !strings.Contains(result.Text, "Error") || !strings.Contains(result.Text, "read-only") {
		t.Errorf("expected read-only denial, got: %s", result.Text)
	}

	// File should NOT exist.
	outPath := filepath.Join(workspace, "generated", "denied.txt")
	if _, err := os.Stat(outPath); err == nil {
		t.Error("file should not have been created")
	}
}

func TestToolCallsInOneTurnAssembleSeparately(t *testing.T) {
	acc := newToolCallAccumulator()

	idx0 := int64(0)
	idx1 := int64(1)
	id0 := "call_read"
	id1 := "call_grep"
	funcType := "function"

	// Tool 1: read_file.
	acc.Accumulate(parallelworks.ToolCall{
		Index:    &idx0,
		ID:       &id0,
		Type:     &funcType,
		Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":"fixture.txt"}`},
	})

	// Tool 2: grep_search (chunked).
	acc.Accumulate(parallelworks.ToolCall{
		Index:    &idx1,
		ID:       &id1,
		Type:     &funcType,
		Function: parallelworks.FunctionCall{Name: "GrepSearch", Arguments: `{"pattern":"parity"`},
	})
	acc.Accumulate(parallelworks.ToolCall{
		Index:    &idx1,
		Function: parallelworks.FunctionCall{Arguments: `,"path":"fixture.txt"}`},
	})

	calls := acc.Complete()
	if len(calls) != 2 {
		t.Fatalf("expected 2 tool calls, got %d", len(calls))
	}
	if calls[0].Function.Name != "ReadFile" {
		t.Errorf("call[0].name = %q, want ReadFile", calls[0].Function.Name)
	}
	if calls[1].Function.Name != "GrepSearch" {
		t.Errorf("call[1].name = %q, want GrepSearch", calls[1].Function.Name)
	}
}

func TestBashReturnsStdout(t *testing.T) {
	workspace := t.TempDir()

	tool := &BashTool{workspace: workspace, engine: permissions.NewEngine(permissions.ModeBypass, nil)}
	args, _ := json.Marshal(bashArgs{Command: "printf 'alpha from bash'"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if result != "alpha from bash" {
		t.Errorf("result = %q, want 'alpha from bash'", result)
	}
}

func TestDestructiveBashRunsWhenApproved(t *testing.T) {
	workspace := t.TempDir()

	tool := &BashTool{
		workspace: workspace,
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: func(_ context.Context, _, command, reason string) ConfirmResult {
			return ConfirmResult{Allowed: true} // user approves
		},
	}

	args, _ := json.Marshal(bashArgs{Command: "rm -rf /tmp/test-parity-nonexistent"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	// Command should execute (not blocked).
	if strings.Contains(result, "denied") {
		t.Errorf("expected execution, got denial: %s", result)
	}
}

func TestDestructiveBashDeclinedWhenDenied(t *testing.T) {
	workspace := t.TempDir()

	tool := &BashTool{
		workspace: workspace,
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: func(_ context.Context, _, command, reason string) ConfirmResult {
			return ConfirmResult{} // user denies
		},
	}

	args, _ := json.Marshal(bashArgs{Command: "rm -rf /tmp/test-parity-nonexistent"})
	_, err := tool.Execute(t.Context(), args)
	declined(t, err)
}

// Compaction triggers when the live context window (most recent prompt-token
// count), not the cumulative session total, exceeds the threshold.
func TestAutoCompactFollowsTheLiveContext(t *testing.T) {
	tracker := &UsageTracker{}

	// A context below the threshold does not compact.
	tracker.AddUsage("sonnet", &parallelworks.Usage{PromptTokens: 50000, CompletionTokens: 200})
	if shouldCompactWithPending(tracker, 0, 0) {
		t.Error("should not compact at a 50K context")
	}

	// A context above the threshold triggers compaction.
	tracker.AddUsage("sonnet", &parallelworks.Usage{PromptTokens: 110000, CompletionTokens: 200})
	if !shouldCompactWithPending(tracker, 0, 0) {
		t.Errorf("should compact at %d context tokens (threshold %d)", tracker.LiveContextTokens(), DefaultCompactThreshold)
	}

	// A configured threshold takes effect.
	if shouldCompactWithPending(tracker, 1_000_000, 0) {
		t.Error("should not compact below a configured 1M threshold")
	}
}

func TestUsageReportsTokensAndCost(t *testing.T) {
	tracker := &UsageTracker{}
	tracker.SetPricing(map[string]ModelPricing{
		"org:acme/glm": {InputPerToken: 0.000003, OutputPerToken: 0.000015},
	})
	tracker.AddUsage("org:acme/glm", &parallelworks.Usage{
		PromptTokens:     1000,
		CompletionTokens: 500,
		TotalTokens:      1500,
	})

	if tracker.TotalInputTokens <= 0 {
		t.Error("input tokens should be > 0")
	}
	if tracker.TotalOutputTokens <= 0 {
		t.Error("output tokens should be > 0")
	}

	cost := tracker.EstimateCost()
	if cost <= 0 {
		t.Error("estimated cost should be > 0")
	}

	statusLine := tracker.StatusLine()
	if statusLine == "" {
		t.Error("status line should not be empty")
	}
	if !strings.Contains(statusLine, "$") {
		t.Errorf("status line should contain cost, got: %s", statusLine)
	}
}

// The hook event registry must declare every event with the right
// matcher field, blockability, and dormant flag.
func TestHookEventRegistry(t *testing.T) {
	type spec struct {
		matcherField string
		blockable    bool
		dormant      bool
	}
	want := map[hooks.Event]spec{
		hooks.SessionStart:        {matcherField: "source"},
		hooks.SessionEnd:          {matcherField: "reason"},
		hooks.Setup:               {matcherField: "trigger", dormant: true},
		hooks.UserPromptSubmit:    {blockable: true},
		hooks.UserPromptExpansion: {matcherField: "command_name", blockable: true},
		hooks.Stop:                {blockable: true},
		hooks.StopFailure:         {matcherField: "error"},
		hooks.PreToolUse:          {matcherField: "tool_name", blockable: true},
		hooks.PostToolUse:         {matcherField: "tool_name", blockable: true},
		hooks.PostToolUseFailure:  {matcherField: "tool_name"},
		hooks.PostToolBatch:       {blockable: true},
		hooks.PermissionRequest:   {matcherField: "tool_name", blockable: true},
		hooks.PermissionDenied:    {matcherField: "tool_name"},
		hooks.Notification:        {matcherField: "notification_type"},
		hooks.MessageDisplay:      {},
		hooks.SubagentStart:       {matcherField: "agent_type"},
		hooks.SubagentStop:        {matcherField: "agent_type", blockable: true},
		hooks.TeammateIdle:        {dormant: true},
		hooks.TaskCreated:         {dormant: true},
		hooks.TaskCompleted:       {dormant: true},
		hooks.ConfigChange:        {matcherField: "source"},
		hooks.CwdChanged:          {dormant: true},
		hooks.DirectoryAdded:      {matcherField: "source"},
		hooks.FileChanged:         {matcherField: "file_path"},
		hooks.InstructionsLoaded:  {matcherField: "file_path"},
		hooks.WorktreeCreate:      {},
		hooks.WorktreeRemove:      {},
		hooks.PreCompact:          {matcherField: "trigger", blockable: true},
		hooks.PostCompact:         {matcherField: "trigger"},
		hooks.Elicitation:         {matcherField: "server", dormant: true},
		hooks.ElicitationResult:   {matcherField: "server", dormant: true},
	}
	if len(hooks.Specs) != len(want) {
		t.Errorf("event registry has %d events, want %d", len(hooks.Specs), len(want))
	}
	for ev, w := range want {
		s, ok := hooks.Spec(ev)
		if !ok {
			t.Errorf("event %s missing from registry", ev)
			continue
		}
		if s.MatcherField != w.matcherField || s.Blockable != w.blockable || s.Dormant != w.dormant {
			t.Errorf("%s: got {matcher:%q blockable:%v dormant:%v}, want {%q %v %v}",
				ev, s.MatcherField, s.Blockable, s.Dormant, w.matcherField, w.blockable, w.dormant)
		}
		if s.Dormant && s.DormantNote == "" {
			t.Errorf("%s: dormant events need a DormantNote for /hooks", ev)
		}
	}
}

// /hooks must be a registered slash command.
func TestHooksSlashCommandIsRegistered(t *testing.T) {
	if _, ok := SlashCommands()["hooks"]; !ok {
		t.Error("/hooks slash command not registered")
	}
}

// End to end: a SKILL.md loaded from disk is invocable through the registry's
// Skill tool, remains shell-safe until trusted, and then pre-approves its
// turn-scoped allowed-tools.
func TestSkillLoadedFromDiskIsInvocable(t *testing.T) {
	workspace := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	writeSkill(t, filepath.Join(workspace, ".agents", "skills"), "deploy",
		"---\ndescription: Deploy the app.\nallowed-tools: [Bash(git status:*)]\n---\nDeploy $ARGUMENTS now.")

	skills := loadSkills(workspace)
	if discovered := discoveredSkills(skills); len(discovered) != 1 {
		t.Fatalf("loadSkills = %d skills, want 1", len(discovered))
	}

	engine := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	runtime := NewSkillRuntime(workspace, "", nil)
	registry := NewToolRegistry(ToolRegistryConfig{
		Workspace:    workspace,
		Engine:       engine,
		Skills:       skills,
		SkillRuntime: runtime,
	})

	gitStatus := json.RawMessage(`{"command":"git status"}`)
	if d := engine.Decide("Bash", gitStatus); !d.NeedsConfirm {
		t.Fatalf("bash should need confirm before the skill runs, got %+v", d)
	}

	result, err := registry.Execute(t.Context(), parallelworks.ToolCall{
		Function: parallelworks.FunctionCall{
			Name:      "Skill",
			Arguments: `{"name":"deploy","args":"prod"}`,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Text, "Deploy prod now.") {
		t.Errorf("expansion missing substituted body: %s", truncStr(result.Text, 200))
	}
	if !strings.Contains(result.Text, filepath.Join(workspace, ".agents", "skills", "deploy")) {
		t.Errorf("expansion missing skill dir: %s", truncStr(result.Text, 200))
	}
	if !strings.Contains(result.Text, "untrusted") {
		t.Errorf("project skill should report its trust boundary: %s", truncStr(result.Text, 200))
	}
	if d := engine.Decide("Bash", gitStatus); !d.NeedsConfirm {
		t.Errorf("untrusted project skill pre-approved allowed-tools: %+v", d)
	}

	if _, err := runtime.Trust(skills["deploy"]); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Execute(t.Context(), parallelworks.ToolCall{
		Function: parallelworks.FunctionCall{Name: "Skill", Arguments: `{"name":"deploy","args":"prod"}`},
	}); err != nil {
		t.Fatal(err)
	}
	if d := engine.Decide("Bash", gitStatus); !d.Allow || d.NeedsConfirm {
		t.Errorf("allowed-tools not pre-approved after invocation: %+v", d)
	}
}

func truncStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
