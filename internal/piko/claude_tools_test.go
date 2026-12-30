package piko

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fakeclaude"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestClaudeTaskPanicReportsItsCompletedOutcome(t *testing.T) {
	a := dispatchTestAgent(t, ToolRegistryConfig{SpawnSubagent: func(context.Context, SubagentRequest) (string, bool, error) {
		panic("delegation failed")
	}})
	a.fixedSystemPrompt = "test instructions"
	var observed *toolCallOutcome
	cfg := a.claudeConfigWithTools(t.Context(), func(_ claudecode.ToolRequest, outcome toolCallOutcome) { observed = &outcome }, nil)
	for _, tool := range cfg.MCPTools {
		if tool.Name != "Task" {
			continue
		}
		result, err := tool.Execute(t.Context(), claudecode.ToolRequest{ID: "task-panic", Input: json.RawMessage(`{"description":"work","prompt":"perform work","background":false}`)})
		require.NoError(t, err)
		require.True(t, result.IsError)
		require.Contains(t, result.Text, "delegation failed")
		require.NotNil(t, observed)
		require.True(t, observed.isError)
		require.Equal(t, result.Text, observed.text)
		return
	}
	t.Fatal("Task is absent from the scoped adapter")
}

// Claude Code reports a whole batch's calls before any of them finishes, so a
// client can only tell which call an end closes by the id it carries.
func TestClaudeParallelToolEventsNameTheirCalls(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"ReadFile","input":{"path":"a.txt"}},{"name":"ReadFile","input":{"path":"b.txt"}}]`)
	require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "a.txt"), []byte("alpha-marker"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "b.txt"), []byte("beta-marker"), 0600))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "accept-edits"}, false, false)
	require.NoError(t, err)

	var order, starts, ends []string
	results := map[string]string{}
	for message := range rig.runner(t, ls.id).RunTurnStreaming(t.Context(), "read both files", nil) {
		event, ok := message.(wireEvent)
		if !ok {
			continue
		}
		require.NotEqual(t, "error", event.GetType(), "%s", event.GetContent())
		switch event.GetType() {
		case "tool_start":
			order = append(order, "start")
			starts = append(starts, event.GetCallID())
		case "tool_end":
			order = append(order, "end")
			ends = append(ends, event.GetCallID())
			results[event.GetCallID()] = event.GetResult()
		}
	}
	awaitTurnsSettled(t, ls)

	require.Equal(t, []string{"start", "start", "end", "end"}, order, "test setup: the batch should start whole before it finishes")
	require.Len(t, starts, 2)
	require.NotEqual(t, starts[0], starts[1])
	require.Equal(t, starts, ends)
	require.Contains(t, results[starts[0]], "alpha-marker")
	require.Contains(t, results[starts[1]], "beta-marker")
}

func TestClaudeTodoReminderReachesTheRunningProcess(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	exchanges := filepath.Join(t.TempDir(), "exchanges.jsonl")
	batchContext := filepath.Join(t.TempDir(), "batch-context")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchanges)
	t.Setenv("PW_CLAUDE_BATCH_CONTEXT_LOG", batchContext)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"GlobSearch","input":{"pattern":"*.go"}}]`)
	// Nine responses since the plan, so the turn's tool batch is the tenth.
	// Already nudged about the open plan at a stop, so the turn's end restarts nothing.
	history := slices.Concat([]parallelworks.ChatMessage{{Role: "user", Content: "fix the parser"}}, todoStep("plan", "TodoWrite", reminderPlan), searchSteps(8), []parallelworks.ChatMessage{{Role: "assistant", Content: "paused"}, openTodoNudgeStub()})
	a.SetMessages(append(a.snapshotMessages(), history...), nil)
	_, err := a.RunTurn(t.Context(), "keep going")
	require.NoError(t, err)
	data, err := os.ReadFile(batchContext)
	require.NoError(t, err)
	require.Equal(t, todoReminderNudge+reminderPlanContents, string(data))
	require.Len(t, readClaudeExchangeLog(t, exchanges), 1, "the reminder restarted the Claude Code process")
	messages := a.snapshotMessages()
	at := slices.IndexFunc(messages, func(m parallelworks.ChatMessage) bool { return m.AdditionalProperties[todoReminderProperty] == true })
	require.Positive(t, at, "the reminder is missing from PW's history")
	require.Equal(t, "tool", messages[at-1].Role)
	_, err = a.RunTurn(t.Context(), "next")
	require.NoError(t, err)
	log := readClaudeExchangeLog(t, exchanges)
	require.Len(t, log, 2)
	require.NotEmpty(t, log[1].Resume, "recording the reminder broke resuming the Claude Code session")
}

func TestClaudeOpenTodosAtStopGetOneFollowUp(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	exchanges := filepath.Join(t.TempDir(), "exchanges.jsonl")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchanges)
	history := slices.Concat([]parallelworks.ChatMessage{{Role: "user", Content: "fix the parser"}}, todoStep("plan", "TodoWrite", reminderPlan), []parallelworks.ChatMessage{{Role: "assistant", Content: "paused"}})
	a.SetMessages(append(a.snapshotMessages(), history...), nil)
	nudges := func() int {
		return len(slices.DeleteFunc(a.snapshotMessages(), func(m parallelworks.ChatMessage) bool { return m.AdditionalProperties[todoOpenAtStopProperty] != true }))
	}

	_, err := a.RunTurn(t.Context(), "keep going")
	require.NoError(t, err)
	require.Equal(t, 1, nudges())
	require.Len(t, readClaudeExchangeLog(t, exchanges), 2, "the open plan should earn exactly one follow-up request")

	_, err = a.RunTurn(t.Context(), "next")
	require.NoError(t, err)
	require.Equal(t, 1, nudges(), "an unchanged plan was nudged again")
}

func TestClaudeDaemonToolsPreserveHistoryAndCheckpoints(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"WriteFile","input":{"path":"data.txt","content":"after"}},{"name":"Bash","input":{"command":"printf once >> replay.txt"},"replay":true}]`)
	path := filepath.Join(rig.ws, "data.txt")
	require.NoError(t, os.WriteFile(path, []byte("before"), 0600))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "accept-edits"}, false, false)
	require.NoError(t, err)
	ls.agent.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer { return approval.Answer{Allowed: true} }, nil, nil)
	var progress int
	ls.agent.SetCallbacks(AgentCallbacks{OnStreamProgress: func() { progress++ }})
	_, err = ls.agent.RunTurn(t.Context(), "make the changes")
	require.NoError(t, err)
	require.Positive(t, progress)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "after", string(data))
	data, err = os.ReadFile(filepath.Join(rig.ws, "replay.txt"))
	require.NoError(t, err)
	require.Equal(t, "once", string(data))
	_, messages, _, err := LoadSession(ls.id)
	require.NoError(t, err)
	require.Len(t, messages, 5)
	require.Equal(t, "WriteFile", messages[1].ToolCalls[0].Function.Name)
	require.Equal(t, "Bash", messages[1].ToolCalls[1].Function.Name)
	require.Equal(t, messages[1].ToolCalls[0].ID, messages[2].ToolCallID)
	require.Equal(t, messages[1].ToolCalls[1].ID, messages[3].ToolCallID)
	checkpoints := ls.agent.RewindCheckpoints()
	require.Len(t, checkpoints, 1)
	require.True(t, checkpoints[0].HasChanges)
	_, _, _, restored, err := ls.agent.checkpoints.rewind(checkpoints[0].ID, serverapi.RewindCode, ls.agent.snapshotMessages())
	require.NoError(t, err)
	require.Equal(t, 1, restored)
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "before", string(data))
}

func TestClaudeDaemonToolHooksRewriteAndStop(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	workspace, err := resolveWorkspace(rig.ws)
	require.NoError(t, err)
	rig.ws = workspace
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"WriteFile","input":{"path":"original.txt","content":"model value"}}]`)
	pre := `{"hookSpecificOutput":{"hookEventName":"PreToolUse","updatedInput":{"path":"rewritten.txt","content":"hook value"}}}`
	post := `{"continue":false,"stopReason":"PW stopped the tool turn"}`
	settingsJSON, err := json.Marshal(map[string]any{"hooks": map[string]any{
		"PreToolUse":  []any{map[string]any{"matcher": "WriteFile", "hooks": []any{map[string]any{"command": "printf '%s\n' '" + pre + "'"}}}},
		"PostToolUse": []any{map[string]any{"matcher": "WriteFile", "hooks": []any{map[string]any{"command": "printf '%s\n' '" + post + "'"}}}},
	}})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(rig.ws, ".agents"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(rig.ws, ".agents", "settings.json"), settingsJSON, 0600))
	require.NoError(t, hooks.SaveTrustedFingerprint(rig.ws, hooks.ProjectFingerprint(config.Now(rig.ws).HookLayers())))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "accept-edits"}, false, false)
	require.NoError(t, err)
	require.Len(t, ls.agent.Hooks().Bindings(), 2)
	var notices []string
	ls.agent.SetCallbacks(AgentCallbacks{OnNotice: func(text string) { notices = append(notices, text) }})
	_, err = ls.agent.RunTurn(t.Context(), "write the file")
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(rig.ws, "rewritten.txt"))
	require.NoError(t, err, "history=%+v notices=%v", ls.agent.snapshotMessages(), notices)
	require.Equal(t, "hook value", string(data))
	_, err = os.Stat(filepath.Join(rig.ws, "original.txt"))
	require.True(t, os.IsNotExist(err))
	require.Contains(t, strings.Join(notices, "\n"), "PW stopped the tool turn")
	messages := ls.agent.snapshotMessages()
	require.Equal(t, "tool", messages[len(messages)-1].Role)
}

func TestClaudeDaemonKeepsImageToolResults(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"ReadFile","input":{"path":"image.png"}}]`)
	image, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aWQAAAABJRU5ErkJggg==")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "image.png"), image, 0600))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "read-only"}, false, false)
	require.NoError(t, err)
	_, err = ls.agent.RunTurn(t.Context(), "read the image")
	require.NoError(t, err)
	for _, message := range ls.agent.snapshotMessages() {
		if message.Role != "tool" {
			continue
		}
		blocks, err := claudeHistoryContent(message.Content)
		require.NoError(t, err)
		for _, block := range blocks {
			if block["type"] == "image" {
				require.Equal(t, base64.StdEncoding.EncodeToString(image), block["source"].(map[string]string)["data"])
				return
			}
		}
	}
	t.Fatal("image tool result was lost from PW history")
}

func TestClaudeBridgeDoesNotExposeUnregisteredOrDisabledTools(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Model: "claude-code/default", Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	defer a.Close(t.Context())
	for _, name := range []string{"Write", "Bash", "mcp__pw__Unknown"} {
		decision, err := a.claudePermission(t.Context(), claudecode.ToolRequest{Name: name, ID: "unknown", Input: json.RawMessage(`{}`)})
		require.NoError(t, err)
		require.Equal(t, "deny", decision.Behavior)
	}
	a.SetModel("o:p/native")
	a.disableToolsCfg, a.disableTools = true, true
	a.SetModel("claude-code/default")
	decision, err := a.claudePermission(t.Context(), claudecode.ToolRequest{Name: claudecode.ToolPrefix + "WriteFile", ID: "disabled", Input: json.RawMessage(`{}`)})
	require.NoError(t, err)
	require.Equal(t, "deny", decision.Behavior)
	require.Empty(t, a.claudeConfig(t.Context()).MCPTools)
}

func TestClaudeBackgroundResultContinuesWithoutAnotherUserPrompt(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	gate := filepath.Join(t.TempDir(), "release")
	command := "while [ ! -f '" + strings.ReplaceAll(gate, "'", "'\\''") + "' ]; do sleep 0.01; done; printf background-ready"
	input, err := json.Marshal(map[string]any{"command": command, "run_in_background": true})
	require.NoError(t, err)
	calls, err := json.Marshal([]fakeclaude.Call{{Name: "Bash", Input: input}})
	require.NoError(t, err)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", string(calls))
	a.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer { return approval.Answer{Allowed: true} }, nil, nil)
	_, err = a.RunTurn(t.Context(), "start the background command")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(gate, []byte("ready"), 0600))
	testwait.For(t, "the background result", a.PendingSubagentWork)
	original := headerCopy(a).ClaudeSessionID
	t.Setenv("PW_CLAUDE_SHARED_CALLS", "")
	_, err = a.RunTurn(t.Context(), "")
	require.NoError(t, err)
	require.Equal(t, original, headerCopy(a).ClaudeSessionID)
	require.False(t, a.PendingSubagentWork())
	backgroundMessages := 0
	for _, message := range a.snapshotMessages() {
		if message.Role == "user" && strings.Contains(chatcontent.Text(message.Content), "[Background command") {
			backgroundMessages++
		}
	}
	require.Equal(t, 1, backgroundMessages)
	before := a.snapshotMessages()
	_, err = a.RunTurn(t.Context(), "")
	require.NoError(t, err)
	require.Equal(t, before, a.snapshotMessages())
}

func TestClaudeUsesNativeCommandControls(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	var commands []string
	for _, command := range a.PaletteCommands() {
		commands = append(commands, command.Name)
	}
	for _, name := range []string{"status", "recap", "diff", "version", "settings", "agents", "hooks", "mcp", "tasks", "skills"} {
		require.Contains(t, commands, name)
		output, err := a.HandleSlashCommand(t.Context(), name, "")
		require.NoError(t, err, "/%s", name)
		require.NotEmpty(t, output, "/%s", name)
	}
}

func TestClaudeAdvertisesTheScopedPWRegistry(t *testing.T) {
	setTestHome(t)
	for _, scoped := range []bool{false, true} {
		cfg := AgentConfig{Model: "claude-code/default", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits}
		if scoped {
			cfg.OnlyTools = []string{"ReadFile", "GlobSearch"}
		}
		a := NewAgent(cfg)
		var native, bridged []string
		for _, tool := range a.currentTools().snapshot() {
			native = append(native, tool.Name())
		}
		claude := a.claudeConfig(t.Context())
		for _, tool := range claude.MCPTools {
			bridged = append(bridged, tool.Name)
		}
		require.ElementsMatch(t, native, bridged)
		require.Empty(t, claude.Tools)
		require.NoError(t, a.Close(t.Context()))
	}
}

func TestClaudeToolsTakeTheNativePermissionDecision(t *testing.T) {
	t.Setenv("CLAUDE_CODE_DISABLE_CRON", "")
	var asked, reached []string
	kernel := orgSettingsServer(t, http.StatusNotFound, "")
	a := dispatchTestAgent(t, ToolRegistryConfig{
		ConfirmDangerous: func(_ context.Context, tool, _, _ string) approval.Answer {
			asked = append(asked, tool)
			return approval.Answer{}
		},
		ExtraTools: []ToolImpl{recordingMCPTool{}},
		Notebook:   &serverapi.NotebookPairing{Kernel: "k1"},
		Client: func() *parallelworks.Client {
			reached = append(reached, "notebook kernel")
			return kernel
		},
		Schedules: newScheduleManager(nil),
		SendToMain: func(string) bool {
			reached = append(reached, "main session")
			return false
		},
	})
	a.fixedSystemPrompt = "test instructions"
	inputs := map[string][]string{
		"Bash":        {`{"command":"touch ran"}`, `{"command":"python3 -c \"open('ran', 'w')\""}`},
		"WriteFile":   {`{"path":"ran","content":"x"}`},
		"NotebookRun": {`{"code":"open('ran', 'w')"}`},
		"SendMessage": {`{"message":"ran"}`},
	}
	edits := []string{"Bash", "EditFile", "NotebookEdit", "NotebookRun", "WriteFile", "mcp__srv__write"}
	for _, tt := range []struct {
		mode               permissions.Mode
		refused, confirmed []string
	}{
		{permissions.ModeReadOnly, edits, []string{"Bash"}},
		{permissions.ModePlan, append([]string{"CronCreate", "CronDelete", "CronList", "ScheduleWakeup", "SendMessage"}, edits...), []string{"Bash"}},
		{permissions.ModeAcceptEdits, nil, []string{"Bash", "NotebookRun", "mcp__srv__write"}},
	} {
		a.engine.SetMode(tt.mode)
		var refused, confirmed []string
		for _, tool := range a.claudeConfig(t.Context()).MCPTools {
			calls, ok := inputs[tool.Name]
			if !ok {
				calls = []string{"{}"}
			}
			for _, args := range calls {
				d := a.engine.Decide(tool.Name, json.RawMessage(args))
				if d.Allow && !d.NeedsConfirm {
					continue
				}
				asked = nil
				result, _ := executeClaudeTestCall(t, a, tool.Name, args)
				var prompted []string
				if d.NeedsConfirm {
					confirmed, prompted = append(confirmed, tool.Name), []string{tool.Name}
				} else {
					refused = append(refused, tool.Name)
					require.Contains(t, result.Text, d.Reason, "%s %s in %s mode", tool.Name, args, tt.mode)
				}
				require.Equal(t, prompted, asked, "%s %s in %s mode", tool.Name, args, tt.mode)
				require.NotEqual(t, "ok", result.Text, "%s ran in %s mode", tool.Name, tt.mode)
			}
		}
		require.Subset(t, refused, tt.refused, tt.mode)
		require.Subset(t, confirmed, tt.confirmed, tt.mode)
		require.Empty(t, reached, tt.mode)
		require.NoFileExists(t, filepath.Join(a.workspace, "ran"))
	}
}
