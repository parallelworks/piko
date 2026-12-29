package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

type claudeLoggedExchange struct {
	Input          json.RawMessage   `json:"input"`
	Resume         string            `json:"resume"`
	ClientComposed bool              `json:"clientComposed"`
	Origin         map[string]string `json:"origin"`
}

func readClaudeExchangeLog(t *testing.T, path string) []claudeLoggedExchange {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var exchanges []claudeLoggedExchange
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	for decoder.More() {
		var exchange claudeLoggedExchange
		require.NoError(t, decoder.Decode(&exchange))
		exchanges = append(exchanges, exchange)
	}
	return exchanges
}

// readClaudeStreamedLog returns the text of each message the fake Claude Code received while it ran.
func readClaudeStreamedLog(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var texts []string
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	for decoder.More() {
		var message struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		require.NoError(t, decoder.Decode(&message))
		var text strings.Builder
		for _, block := range message.Content {
			text.WriteString(block.Text)
		}
		texts = append(texts, text.String())
	}
	return texts
}

func TestClaudeSteeringAtToolBoundaries(t *testing.T) {
	for _, scenario := range []string{"direction", "withdraw", "send now"} {
		t.Run(scenario, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			a.SetPermissionModeByName(t.Context(), "bypass-permissions")
			slow := slowTool{started: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(slow.release) })
			defer release()
			a.currentTools().register(slow)
			logPath := filepath.Join(t.TempDir(), "exchanges.jsonl")
			t.Setenv("PW_CLAUDE_EXCHANGE_LOG", logPath)
			streamedPath := filepath.Join(t.TempDir(), "streamed.jsonl")
			t.Setenv("PW_CLAUDE_STREAMED_LOG", streamedPath)
			t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(t.TempDir(), "called"))
			t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Slow","input":{}},{"name":"Bash","input":{"command":"printf ran > after.txt"}}]`)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			events := a.RunTurnStreaming(ctx, "start the work")
			select {
			case <-slow.started:
			case <-time.After(5 * time.Second):
				t.Fatal("the native tool did not start")
			}
			note := "direction-marker " + strings.Repeat("keep the entire instruction ", 700)
			id, delivered := a.Steer(note)
			require.True(t, delivered)
			switch scenario {
			case "withdraw":
				require.Equal(t, []string{id}, a.withdrawUserNotes([]string{id}))
			case "send now":
				a.SendNow()
			}
			if scenario != "send now" {
				release()
			}
			var notices []string
			for event := range events {
				if event, ok := event.(AgentStreamEvent); ok {
					require.NotEqual(t, "error", event.Type, event.Content)
					if event.Type == "user_note" {
						notices = append(notices, event.NoteID)
					}
				}
			}
			require.Len(t, readClaudeExchangeLog(t, logPath), 1)
			if scenario == "withdraw" {
				require.Empty(t, notices)
				require.NoFileExists(t, streamedPath)
			} else {
				require.Equal(t, []string{note}, readClaudeStreamedLog(t, streamedPath))
				require.Equal(t, []string{id}, notices)
			}
			_, statErr := os.Stat(filepath.Join(a.workspace, "after.txt"))
			if scenario == "send now" {
				require.ErrorIs(t, statErr, os.ErrNotExist)
				release()
				testwait.For(t, "the detached tool result", a.PendingSubagentWork)
			} else {
				require.NoError(t, statErr)
			}
			require.Len(t, a.RewindCheckpoints(), 1)
			messages := a.snapshotMessages()
			notes := 0
			for i, message := range messages {
				if message.Role == "user" && chatcontent.Text(message.Content) == note {
					notes++
					require.Equal(t, "tool", messages[i-1].Role)
				}
			}
			if scenario == "withdraw" {
				require.Zero(t, notes)
			} else {
				require.Equal(t, 1, notes)
			}
		})
	}
}

func TestClaudeHandsMidBatchDirectionToTheRunningProcess(t *testing.T) {
	for _, taken := range []bool{true, false} {
		t.Run(fmt.Sprintf("taken=%t", taken), func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			a.SetPermissionModeByName(t.Context(), "bypass-permissions")
			slow := slowTool{started: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(slow.release) })
			defer release()
			a.currentTools().register(slow)
			logPath := filepath.Join(t.TempDir(), "exchanges.jsonl")
			t.Setenv("PW_CLAUDE_EXCHANGE_LOG", logPath)
			streamedPath := filepath.Join(t.TempDir(), "streamed.jsonl")
			t.Setenv("PW_CLAUDE_STREAMED_LOG", streamedPath)
			if !taken {
				t.Setenv("PW_CLAUDE_IGNORE_STREAMED", "1")
			}
			t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(t.TempDir(), "called"))
			t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Slow","input":{}}]`)
			events := a.RunTurnStreaming(t.Context(), "start the work")
			select {
			case <-slow.started:
			case <-time.After(5 * time.Second):
				t.Fatal("the native tool did not start")
			}
			_, delivered := a.Steer("also merged the other PR")
			require.True(t, delivered)
			release()
			for event := range events {
				if event, ok := event.(AgentStreamEvent); ok {
					require.NotEqual(t, "error", event.Type, event.Content)
				}
			}
			messages := a.snapshotMessages()
			notes := 0
			for i, message := range messages {
				require.NotEqual(t, "late answer", chatcontent.Text(message.Content))
				if message.Role == "user" && chatcontent.Text(message.Content) == "also merged the other PR" {
					notes++
					require.Equal(t, "tool", messages[i-1].Role)
				}
			}
			require.Equal(t, 1, notes)
			session := headerCopy(a)
			require.NotEmpty(t, session.ClaudeSessionID)
			exchanges := readClaudeExchangeLog(t, logPath)
			if taken {
				require.Len(t, exchanges, 1)
				require.Equal(t, []string{"also merged the other PR"}, readClaudeStreamedLog(t, streamedPath))
			} else {
				require.Len(t, exchanges, 2)
				require.Contains(t, string(exchanges[1].Input), claudeMissedNoteReminder)
				transcript, err := os.ReadFile(exchanges[1].Resume)
				require.NoError(t, err)
				require.Contains(t, string(transcript), "also merged the other PR")
			}

			_, err := a.RunTurn(t.Context(), "the next request")
			require.NoError(t, err)
			next := readClaudeExchangeLog(t, logPath)
			require.Len(t, next, len(exchanges)+1)
			last := next[len(next)-1]
			require.Equal(t, session.ClaudeTranscriptPath, last.Resume)
			require.NotContains(t, string(last.Input), "No response requested")
			require.Contains(t, string(last.Input), "the next request")
		})
	}
}

func TestClaudeRestartsForDirectionAfterARejectionStoppedTheBatch(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	a.engine.SetRules(nil)
	a.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer { return approval.Answer{} }, nil, nil)
	logPath := filepath.Join(t.TempDir(), "exchanges.jsonl")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", logPath)
	streamedPath := filepath.Join(t.TempDir(), "streamed.jsonl")
	t.Setenv("PW_CLAUDE_STREAMED_LOG", streamedPath)
	t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(t.TempDir(), "called"))
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Bash","input":{"command":"printf ran > after.txt"}}]`)
	for event := range a.RunTurnStreaming(t.Context(), "start the work") {
		switch event := event.(type) {
		case confirmRequestMsg:
			_, delivered := a.Steer("try the other approach")
			require.True(t, delivered)
			event.Result <- approval.Answer{}
		case AgentStreamEvent:
			require.NotEqual(t, "error", event.Type, event.Content)
		}
	}
	exchanges := readClaudeExchangeLog(t, logPath)
	require.Len(t, exchanges, 2)
	require.Contains(t, string(exchanges[1].Input), "try the other approach")
	require.NoFileExists(t, streamedPath)
	require.NoFileExists(t, filepath.Join(a.workspace, "after.txt"))
}

func TestClaudeExplainsTheReplyClaudeCodeAddsWhenARestartEndsOnToolResults(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	a.SetPermissionModeByName(t.Context(), "bypass-permissions")
	a.currentTools().register(sendNowTool{press: func() { a.currentTools().register(mcpStubTool{name: "new-catalog-tool"}) }})
	logPath := filepath.Join(t.TempDir(), "exchanges.jsonl")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", logPath)
	t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(t.TempDir(), "called"))
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Check","input":{}}]`)
	_, err := a.RunTurn(t.Context(), "start the work")
	require.NoError(t, err)
	exchanges := readClaudeExchangeLog(t, logPath)
	require.Len(t, exchanges, 2)
	transcript, err := os.ReadFile(exchanges[1].Resume)
	require.NoError(t, err)
	var tail struct {
		Type    string `json:"type"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
		} `json:"message"`
	}
	for line := range strings.Lines(string(transcript)) {
		var record struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Type != "" {
			require.NoError(t, json.Unmarshal([]byte(line), &tail))
		}
	}
	require.Equal(t, "user", tail.Type)
	require.Equal(t, "tool_result", tail.Message.Content[0].Type)
	inputs := make([][]map[string]any, len(exchanges))
	for i, exchange := range exchanges {
		require.NoError(t, json.Unmarshal(exchange.Input, &inputs[i]))
	}
	note := map[string]any{"type": "text", "text": systemReminder(claudeResumedReplyNote)}
	require.Equal(t, note, inputs[1][0])
	require.NotContains(t, inputs[0], note)
}

func TestClaudeSteeringWithSavedPastes(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	slow := slowTool{started: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(slow.release) })
	defer release()
	a.currentTools().register(slow)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"Slow","input":{}}]`)
	t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(t.TempDir(), "once"))
	logPath := filepath.Join(t.TempDir(), "exchanges.jsonl")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", logPath)
	streamedPath := filepath.Join(t.TempDir(), "streamed.jsonl")
	t.Setenv("PW_CLAUDE_STREAMED_LOG", streamedPath)
	saved, err := a.SaveTextAttachment("first pasted instruction\nsecond pasted instruction\n")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events := a.RunTurnStreaming(ctx, "begin the work")
	select {
	case <-slow.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the PW tool did not start")
	}
	typed := "also " + saved.Placeholder
	note, err := a.pasteNote(a, typed, []serverapi.PasteRef{{Placeholder: saved.Placeholder, Id: saved.Id, Session: saved.Session}}, nil, false)
	require.NoError(t, err)
	id, delivered := a.steer(note)
	require.True(t, delivered)
	release()
	var notes []AgentStreamEvent
	for event := range events {
		if event, ok := event.(AgentStreamEvent); ok {
			require.NotEqual(t, "error", event.Type, event.Content)
			if event.Type == "user_note" {
				notes = append(notes, event)
			}
		}
	}
	require.Len(t, notes, 1)
	require.Equal(t, id, notes[0].NoteID)
	require.Equal(t, typed, notes[0].Content)
	require.Len(t, notes[0].Pastes, 1)
	require.Len(t, readClaudeExchangeLog(t, logPath), 1)
	streamed := readClaudeStreamedLog(t, streamedPath)
	require.Len(t, streamed, 1)
	require.Contains(t, streamed[0], "second pasted instruction")
}

func TestClaudeSendNowDuringAReplyPreservesDirection(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	logPath := filepath.Join(t.TempDir(), "exchanges.jsonl")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", logPath)
	t.Setenv("PW_CLAUDE_INPUT_PARTIAL", "1")
	t.Setenv("PW_CLAUDE_PARTIAL_ONCE", filepath.Join(t.TempDir(), "started"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	steered := false
	for event := range a.RunTurnStreaming(ctx, "first request") {
		if event, ok := event.(AgentStreamEvent); ok {
			require.NotEqual(t, "error", event.Type, event.Content)
			if event.Type == "chunk" && !steered {
				steered = true
				_, delivered := a.Steer("new direction")
				require.True(t, delivered)
				a.SendNow()
			}
		}
	}
	require.True(t, steered)
	exchanges := readClaudeExchangeLog(t, logPath)
	require.Len(t, exchanges, 2)
	require.Contains(t, string(exchanges[1].Input), "new direction")
	messages := a.snapshotMessages()
	require.Len(t, messages, 4)
	require.Equal(t, "partial answer", messages[1].Content)
	require.Equal(t, "new direction", messages[2].Content)
	input, output := a.UsageTokens()
	require.EqualValues(t, 8, input)
	require.EqualValues(t, 4, output)
}

func TestClaudeWithdrawAfterSendNowRestoresTheReply(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	logPath := filepath.Join(t.TempDir(), "exchanges.jsonl")
	gate := filepath.Join(t.TempDir(), "release")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", logPath)
	t.Setenv("PW_CLAUDE_INPUT_PARTIAL", "1")
	t.Setenv("PW_CLAUDE_PARTIAL_ONCE", filepath.Join(t.TempDir(), "started"))
	t.Setenv("PW_CLAUDE_CANCEL_GATE", gate)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	steered := false
	for event := range a.RunTurnStreaming(ctx, "the original request") {
		if event, ok := event.(AgentStreamEvent); ok {
			require.NotEqual(t, "error", event.Type, event.Content)
			if event.Type == "chunk" && !steered {
				steered = true
				id, delivered := a.Steer("withdraw this direction")
				require.True(t, delivered)
				a.SendNow()
				require.Equal(t, []string{id}, a.withdrawUserNotes([]string{id}))
				require.NoError(t, os.WriteFile(gate, []byte("ready"), 0600))
			}
		}
	}
	require.True(t, steered)
	exchanges := readClaudeExchangeLog(t, logPath)
	require.Len(t, exchanges, 2)
	require.Contains(t, string(exchanges[1].Input), "the original request")
	messages := a.snapshotMessages()
	require.Len(t, messages, 2)
	require.Equal(t, "the original request", messages[0].Content)
	require.NotContains(t, chatcontent.Text(messages[1].Content), "partial answer")
}

func TestClaudeWithdrawAfterSendNowBeforeOutputKeepsThePrompt(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	_, err := a.RunTurn(t.Context(), "an earlier request")
	require.NoError(t, err)
	logPath := filepath.Join(t.TempDir(), "exchanges.jsonl")
	started := filepath.Join(t.TempDir(), "started")
	gate := filepath.Join(t.TempDir(), "release")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", logPath)
	t.Setenv("PW_CLAUDE_INPUT_PARTIAL", "1")
	t.Setenv("PW_CLAUDE_PARTIAL_ONCE", filepath.Join(t.TempDir(), "claimed"))
	t.Setenv("PW_CLAUDE_PARTIAL_STARTED", started)
	t.Setenv("PW_CLAUDE_CANCEL_GATE", gate)
	events := a.RunTurnStreaming(t.Context(), "the second request")
	testwait.For(t, "the native run to start", func() bool { _, err := os.Stat(started); return err == nil })
	id, delivered := a.Steer("withdraw this direction")
	require.True(t, delivered)
	a.SendNow()
	require.Equal(t, []string{id}, a.withdrawUserNotes([]string{id}))
	require.NoError(t, os.WriteFile(gate, []byte("ready"), 0600))
	for event := range events {
		if event, ok := event.(AgentStreamEvent); ok {
			require.NotEqual(t, "error", event.Type, event.Content)
		}
	}
	exchanges := readClaudeExchangeLog(t, logPath)
	require.Len(t, exchanges, 2)
	require.Contains(t, string(exchanges[1].Input), "the second request")
	messages := a.snapshotMessages()
	require.Equal(t, "the second request", chatcontent.Text(messages[len(messages)-2].Content))
	require.Equal(t, "assistant", messages[len(messages)-1].Role)
}

func TestClaudeSharesNativeBatchHookSemantics(t *testing.T) {
	for _, scenario := range []string{"post-tool stop", "batch stop", "batch feedback"} {
		t.Run(scenario, func(t *testing.T) {
			a, _ := claudeCompletionAgent(t)
			logPath := filepath.Join(t.TempDir(), "exchanges.jsonl")
			t.Setenv("PW_CLAUDE_EXCHANGE_LOG", logPath)
			t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(t.TempDir(), "called"))
			t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"WriteFile","input":{"path":"one.txt","content":"one"}},{"name":"WriteFile","input":{"path":"two.txt","content":"two"}}]`)
			event := "PostToolBatch"
			response := `{"continue":false,"stopReason":"PW batch stopped"}`
			if scenario == "post-tool stop" {
				event = "PostToolUse"
			}
			if scenario == "batch feedback" {
				response = `{"hookSpecificOutput":{"hookEventName":"PostToolBatch","additionalContext":"batch-feedback-marker"}}`
			}
			binding, err := json.Marshal(map[string]any{"hooks": []map[string]string{{"command": "printf x >> hook-runs\nprintf '%s\\n' '" + response + "'"}}})
			require.NoError(t, err)
			cfg, warnings := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{event: {binding}}}})
			require.Empty(t, warnings)
			a.AttachHooks(hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: a.workspace}))
			var notices []string
			queued := sync.OnceFunc(func() { a.queueUserNote(userNote{text: "direction retained after the hook stop"}) })
			a.SetCallbacks(AgentCallbacks{
				OnNotice: func(text string) { notices = append(notices, text) },
				OnToolEnd: func(_, _, _, _ string, _ bool) {
					if scenario == "post-tool stop" {
						queued()
					}
				},
			})
			_, err = a.RunTurn(t.Context(), "write both files")
			require.NoError(t, err)
			for _, name := range []string{"one", "two"} {
				data, err := os.ReadFile(filepath.Join(a.workspace, name+".txt"))
				require.NoError(t, err)
				require.Equal(t, name, string(data))
			}
			runs, err := os.ReadFile(filepath.Join(a.workspace, "hook-runs"))
			require.NoError(t, err)
			if scenario == "post-tool stop" {
				require.Equal(t, "xx", string(runs))
			} else {
				require.Equal(t, "x", string(runs))
			}
			exchanges := readClaudeExchangeLog(t, logPath)
			if scenario == "batch feedback" {
				require.Len(t, exchanges, 2)
				require.Contains(t, string(exchanges[1].Input), "batch-feedback-marker")
			} else {
				require.Len(t, exchanges, 1)
				require.Equal(t, 1, strings.Count(strings.Join(notices, "\n"), "PW batch stopped"))
				messages := a.snapshotMessages()
				if scenario == "post-tool stop" {
					require.Equal(t, "direction retained after the hook stop", messages[len(messages)-1].Content)
					require.Empty(t, headerCopy(a).ClaudeSessionID)
					_, err = a.RunTurn(t.Context(), "continue after the hook stop")
					require.NoError(t, err)
					transcript, err := os.ReadFile(headerCopy(a).ClaudeTranscriptPath)
					require.NoError(t, err)
					require.Contains(t, string(transcript), "direction retained after the hook stop")
				} else {
					require.Equal(t, "tool", messages[len(messages)-1].Role)
				}
			}
		})
	}
}
