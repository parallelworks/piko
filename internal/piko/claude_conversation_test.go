package piko

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConversationRewindAcrossBackends(t *testing.T) {
	for _, model := range []string{"o:p/native", "claude-code/default"} {
		for _, mode := range []serverapi.RewindMode{serverapi.RewindCode, serverapi.RewindConversation, serverapi.RewindCodeAndConversation} {
			t.Run(model+"/"+string(mode), func(t *testing.T) {
				var edit atomic.Bool
				var continued atomic.Value
				modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					// The request that names the session can arrive during any turn, and quotes only the first prompt.
					if strings.Contains(string(body), "continue-after-rewind") {
						continued.Store(string(body))
					}
					w.Header().Set("Content-Type", "text/event-stream")
					if strings.Contains(string(body), "discard-second-marker") && edit.CompareAndSwap(true, false) {
						_, _ = fmt.Fprint(w, sseToolCall("WriteFile", map[string]string{"path": "data.txt", "content": "after"}))
					} else {
						_, _ = fmt.Fprint(w, sseText("answer"))
					}
				}))
				t.Cleanup(modelServer.Close)
				rig := newClientTestRigWithModel(t, modelServer.URL)
				installClaudeTestBinary(t)
				ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: model, PermissionMode: "accept-edits"}, false, false)
				require.NoError(t, err)
				skipModelMetadata(ls.agent)
				file := filepath.Join(rig.ws, "data.txt")
				require.NoError(t, os.WriteFile(file, []byte("before"), 0600))
				_, err = ls.agent.RunTurn(t.Context(), "retain-first-marker")
				require.NoError(t, err)
				before := ls.agent.snapshotMessages()
				edit.Store(true)
				t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"WriteFile","input":{"path":"data.txt","content":"after"}}]`)
				_, err = ls.agent.RunTurn(t.Context(), "discard-second-marker")
				require.NoError(t, err)
				if serverapi.IsClaudeModel(model) {
					require.True(t, edit.Load(), "Claude used platform inference")
				}
				checkpoints := ls.agent.RewindCheckpoints()
				require.Len(t, checkpoints, 2)
				runner := rig.runner(t, ls.id)
				var commands []string
				for _, command := range runner.PaletteCommands() {
					commands = append(commands, command.Name)
				}
				require.Contains(t, commands, "rewind")
				require.Contains(t, commands, "fork")
				result, err := runner.Rewind(t.Context(), checkpoints[0].ID, mode)
				require.NoError(t, err)
				require.Equal(t, "discard-second-marker", result.Prompt)
				conversation := mode != serverapi.RewindCode
				if conversation {
					require.Equal(t, before, ls.agent.snapshotMessages())
				} else {
					require.Greater(t, len(ls.agent.snapshotMessages()), len(before))
				}
				data, err := os.ReadFile(file)
				require.NoError(t, err)
				if mode == serverapi.RewindConversation {
					require.Equal(t, "after", string(data))
					require.Zero(t, result.FilesRestored)
				} else {
					require.Equal(t, "before", string(data))
					require.Equal(t, 1, result.FilesRestored)
				}
				retained, _, err := LoadRetained(ls.id)
				require.NoError(t, err)
				var retainedText strings.Builder
				for _, record := range retained {
					retainedText.WriteString(record.Text)
				}
				require.Contains(t, retainedText.String(), "retain-first-marker")
				require.Equal(t, !conversation, strings.Contains(retainedText.String(), "discard-second-marker"))
				oldClaude := headerCopy(ls.agent).ClaudeSessionID
				header, messages, activations, err := LoadSession(ls.id)
				require.NoError(t, err)
				resumed := NewAgent(AgentConfig{Client: rig.sdk, Model: model, Workspace: rig.ws, Mode: permissions.ModeAcceptEdits})
				t.Cleanup(func() { resumed.Close(t.Context()) })
				resumed.ResumeLoadedSession(t.Context(), header, messages, activations)
				skipModelMetadata(resumed)
				t.Setenv("PW_CLAUDE_SHARED_CALLS", "")
				edit.Store(false)
				_, err = resumed.RunTurn(t.Context(), "continue-after-rewind")
				require.NoError(t, err)
				var request string
				if serverapi.IsClaudeModel(model) {
					current := headerCopy(resumed)
					data, err := os.ReadFile(current.ClaudeTranscriptPath)
					require.NoError(t, err)
					request = string(data)
					if conversation {
						require.NotEqual(t, oldClaude, current.ClaudeSessionID)
					}
				} else {
					request, _ = continued.Load().(string)
				}
				require.Contains(t, request, "retain-first-marker")
				require.Equal(t, !conversation, strings.Contains(request, "discard-second-marker"))
				data, err = os.ReadFile(file)
				require.NoError(t, err)
				require.Equal(t, mode == serverapi.RewindConversation, string(data) == "after", "continuation replayed a historical edit")
			})
		}
	}
}

func TestForkPreservesIndependentConversationState(t *testing.T) {
	for _, model := range []string{"o:p/native", "claude-code/default"} {
		t.Run(model, func(t *testing.T) {
			rig := newClientTestRig(t)
			installClaudeTestBinary(t)
			_, err := claudecode.CreateAccountConfig(t.Context(), "work")
			require.NoError(t, err)
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: model, ClaudeAccount: "work", PermissionMode: "plan", Effort: "high", RemoteControl: new(true)}, false, false)
			require.NoError(t, err)
			skipModelMetadata(ls.agent)
			ls.agent.SetOwner("user:owner@example.invalid")
			_, err = ls.agent.WritePlanFile("# Parent plan")
			require.NoError(t, err)
			image, err := base64.StdEncoding.DecodeString(claudeTestPNG)
			require.NoError(t, err)
			imagePath, err := ls.agent.SaveImageAttachment(1, image, "image/png")
			require.NoError(t, err)
			prompt, _ := pointerMessage(t, ls.agent, "parent-marker "+imagePath+" ", numberedPaste(400))
			_, err = ls.agent.runTurn(t.Context(), promptText(prompt), messagePasteRecords(prompt), turnEmitter{}, []modelimage.Attachment{{Mime: "image/png", Data: image}})
			require.NoError(t, err)
			childID := SubagentSessionId(ls.id, "task-1")
			require.NoError(t, SaveSession(&Session{Id: childID, Model: "claude-code/default", ClaudeAccount: "work", ClaudeSessionID: "parent-runtime", ClaudeTranscriptPath: "/parent-runtime.jsonl", ClaudeHistoryDigest: "parent-digest", Workspace: rig.ws}))
			require.NoError(t, AppendMessageAs(childID, parallelworks.ChatMessage{Role: "user", Content: "child-marker"}, ""))
			runner := rig.runner(t, ls.id)
			copy, err := runner.ForkSession("", nil)
			require.NoError(t, err)
			header, messages, activations, err := LoadSession(copy.Id)
			require.NoError(t, err)
			parent := headerCopy(ls.agent)
			require.Equal(t, parent.ClaudeAccount, header.ClaudeAccount)
			require.Equal(t, parent.PermissionMode, header.PermissionMode)
			require.Equal(t, parent.Effort, header.Effort)
			require.Equal(t, parent.RemoteControl, header.RemoteControl)
			require.Equal(t, parent.Owner, header.Owner)
			require.Empty(t, header.ClaudeSessionID)
			require.Empty(t, header.ClaudeTranscriptPath)
			require.Empty(t, header.ClaudeHistoryDigest)
			require.True(t, messagesHaveImages(messages))
			require.NotEqual(t, parent.PlanPath, header.PlanPath)
			data, err := os.ReadFile(header.PlanPath)
			require.NoError(t, err)
			require.Equal(t, "# Parent plan\n", string(data))
			child, _, _, err := LoadSession(SubagentSessionId(copy.Id, "task-1"))
			require.NoError(t, err)
			require.Equal(t, "work", child.ClaudeAccount)
			require.Empty(t, child.ClaudeSessionID)
			require.Empty(t, child.ClaudeTranscriptPath)
			fork := NewAgent(AgentConfig{Client: rig.sdk, Model: model, Workspace: rig.ws, Mode: permissions.ModePlan})
			t.Cleanup(func() { fork.Close(t.Context()) })
			fork.ResumeLoadedSession(t.Context(), header, messages, activations)
			skipModelMetadata(fork)
			forkImage, err := appdirs.CachePath("code-images", copy.Id, filepath.Base(imagePath))
			require.NoError(t, err)
			require.Contains(t, promptText(messages[0]), forkImage)
			_, err = fork.SaveImageAttachment(1, []byte("replacement"), "image/png")
			require.NoError(t, err)
			data, err = os.ReadFile(imagePath)
			require.NoError(t, err)
			require.Equal(t, image, data, "fork overwrote the parent's image")
			_, err = fork.SaveImageAttachment(1, image, "image/png")
			require.NoError(t, err)
			_, err = fork.WritePlanFile("# Fork plan")
			require.NoError(t, err)
			parentPlan, _ := ls.agent.SavedPlan()
			require.Equal(t, "# Parent plan", parentPlan)
			require.NoError(t, deleteSession(ls.id))
			_, err = fork.RunTurn(t.Context(), "fork-only-marker")
			require.NoError(t, err)
			data, err = os.ReadFile(forkImage)
			require.NoError(t, err)
			require.Equal(t, image, data)
			require.Equal(t, "work", fork.ClaudeAccount())
			if serverapi.IsClaudeModel(model) {
				require.NotEqual(t, parent.ClaudeSessionID, headerCopy(fork).ClaudeSessionID)
			}
			body, path := fork.SavedPlan()
			require.Equal(t, "# Fork plan", body)
			require.Equal(t, header.PlanPath, path)
		})
	}
}

func TestNativeClaudeAgentConversationOperations(t *testing.T) {
	var requests, edits atomic.Int32
	a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		var request struct {
			Messages json.RawMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		n := requests.Add(1)
		if n == 2 {
			edits.Add(1)
			writeClaudeModelResponse(t, w, map[string]any{"type": "tool_use", "id": "edit-call", "name": claudecode.ToolName("WriteFile"), "input": map[string]string{"path": "data.txt", "content": "after"}}, "tool_use", n, nil)
			return
		}
		if n >= 4 {
			assert.Contains(t, string(request.Messages), "retained-first-marker")
			assert.NotContains(t, string(request.Messages), "discard-second-marker")
			assert.NotContains(t, string(request.Messages), "edit-call")
		}
		if n == 5 {
			assert.Contains(t, string(request.Messages), "rewind-continuation-marker")
			assert.Contains(t, string(request.Messages), "fork-continuation-marker")
		}
		writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": fmt.Sprintf("answer %d", n)}, "end_turn", n, nil)
	})
	file := filepath.Join(a.workspace, "data.txt")
	require.NoError(t, os.WriteFile(file, []byte("before"), 0600))
	_, err := a.RunTurn(t.Context(), "retained-first-marker")
	require.NoError(t, err)
	_, err = a.RunTurn(t.Context(), "discard-second-marker")
	require.NoError(t, err)
	oldID := headerCopy(a).ClaudeSessionID
	checkpoints := a.RewindCheckpoints()
	require.Len(t, checkpoints, 2)
	result, err := a.Rewind(t.Context(), checkpoints[0].ID, serverapi.RewindCodeAndConversation)
	require.NoError(t, err)
	require.Equal(t, 1, result.FilesRestored)
	_, err = a.RunTurn(t.Context(), "rewind-continuation-marker")
	require.NoError(t, err)
	require.NotEqual(t, oldID, headerCopy(a).ClaudeSessionID)
	parent := a.snapshotMessages()
	forked, err := forkSavedSession(a.SessionId(), "")
	require.NoError(t, err)
	header, messages, activations, err := LoadSession(forked.Id)
	require.NoError(t, err)
	fork := NewAgent(AgentConfig{Client: a.currentClient(), Model: a.Model(), Workspace: a.workspace, Mode: permissions.ModeBypass})
	t.Cleanup(func() { fork.Close(t.Context()) })
	fork.ResumeLoadedSession(t.Context(), header, messages, activations)
	suppressAutoName(fork)
	_, err = fork.RunTurn(t.Context(), "fork-continuation-marker")
	require.NoError(t, err)
	require.Equal(t, parent, a.snapshotMessages())
	require.NotEqual(t, headerCopy(a).ClaudeSessionID, headerCopy(fork).ClaudeSessionID)
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "before", string(data))
	require.EqualValues(t, 1, edits.Load())
	require.EqualValues(t, 5, requests.Load())
}

func TestClaudeHistoryCopiesStayBounded(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	_, err := a.RunTurn(t.Context(), "base-history-marker")
	require.NoError(t, err)
	dir, err := appdirs.CachePath("code-claude", a.SessionId())
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0700))
	note := filepath.Join(dir, "keep-notes.jsonl")
	require.NoError(t, os.WriteFile(note, []byte("unmanaged"), 0600))
	other := filepath.Join(t.TempDir(), uuid.NewString()+".jsonl")
	require.NoError(t, os.WriteFile(other, []byte("other conversation"), 0600))
	link := filepath.Join(dir, uuid.NewString()+".jsonl")
	require.NoError(t, os.Symlink(other, link))
	childDir := filepath.Join(dir, "subagents")
	require.NoError(t, os.Mkdir(childDir, 0700))
	child := filepath.Join(childDir, uuid.NewString()+".jsonl")
	require.NoError(t, os.WriteFile(child, []byte("child"), 0600))
	for range 6 {
		a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "rebuild-history-marker"})
		_, err := a.RunTurn(t.Context(), "continue")
		require.NoError(t, err)
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		copies := 0
		for _, entry := range entries {
			if entry.Type().IsRegular() && entry.Name() != filepath.Base(note) {
				copies++
			}
		}
		require.LessOrEqual(t, copies, 2)
		data, err := os.ReadFile(headerCopy(a).ClaudeTranscriptPath)
		require.NoError(t, err)
		require.Contains(t, string(data), "base-history-marker")
	}
	for _, path := range []string{note, other, link, child} {
		_, err := os.Lstat(path)
		require.NoError(t, err)
	}
}

func TestForkRebasesImagesBeforeSavedPastes(t *testing.T) {
	from, to := "/cache/code-images/parent", "/cache/code-images/longer-fork-id"
	prompt, records := expandPastes("see "+from+"/image-1.png [Pasted text #1 +9 lines] then "+from+"/image-2.png", []resolvedPaste{{placeholder: "[Pasted text #1 +9 lines]", id: 1, path: "/cache/code-pastes/parent/paste-1.txt", lines: 9, bytes: 900}})
	message := parallelworks.ChatMessage{Role: "user", Content: prompt}
	markPasteRecords(&message, records)
	changed, ok := rebasePastes(message, from, to)
	require.True(t, ok)
	require.Equal(t, "see "+to+"/image-1.png [Pasted text #1 +9 lines] then "+to+"/image-2.png", displayText(promptText(changed), messagePasteRecords(changed)))
	require.Contains(t, promptText(message), from+"/image-1.png")
}
