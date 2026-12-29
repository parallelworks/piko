package piko

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The message a run starts with can hold text nobody typed, such as a skill's, so it isn't marked as a person's.
func TestClaudeRunSendsItsFirstMessageAsWritten(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	exchanges := filepath.Join(t.TempDir(), "exchanges.jsonl")
	t.Setenv("PW_CLAUDE_EXCHANGE_LOG", exchanges)
	for _, prompt := range []string{"see @notes.txt", "see the notes"} {
		_, err := a.RunTurn(t.Context(), prompt)
		require.NoError(t, err)
	}
	logged := readClaudeExchangeLog(t, exchanges)
	require.Len(t, logged, 2)
	require.True(t, logged[0].ClientComposed)
	require.False(t, logged[1].ClientComposed)
	for _, exchange := range logged {
		require.Empty(t, exchange.Origin)
	}
}

func TestNativeClaudeAgentSendsATypedFileOnce(t *testing.T) {
	const typedFile, pastedFile, outsideFile = "typed-file-contents", "pasted-file-contents", "outside-file-contents"
	var mu sync.Mutex
	var bodies []string
	a := nativeClaudeAgent(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			_, _ = fmt.Fprint(w, `{"input_tokens":10}`)
			return
		}
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		mu.Lock()
		bodies = append(bodies, string(body))
		n := int32(len(bodies))
		mu.Unlock()
		writeClaudeModelResponse(t, w, map[string]any{"type": "text", "text": "noted"}, "end_turn", n, nil)
	})
	outside := filepath.Join(t.TempDir(), "outside.txt")
	for path, text := range map[string]string{filepath.Join(a.workspace, "typed.txt"): typedFile, filepath.Join(a.workspace, "pasted.txt"): pastedFile, outside: outsideFile} {
		require.NoError(t, os.WriteFile(path, []byte(text), 0600))
	}
	typed, pasted := "compare @typed.txt and @"+outside+" with ", "log line\n@pasted.txt was read\nend"
	paste := pasteRecord{Placeholder: "[Pasted text #1 +2 lines]", Id: 1, Lines: 3, Bytes: len(pasted), Inline: true, Offset: len(typed), Length: len(pasted)}
	for event := range a.runTurnStreaming(t.Context(), typed+pasted, []pasteRecord{paste}, nil) {
		if event, ok := event.(AgentStreamEvent); ok {
			require.NotEqual(t, "error", event.Type, event.Content)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, bodies, 1)
	require.Contains(t, bodies[0], "@pasted.txt was read")
	require.Equal(t, 1, strings.Count(bodies[0], typedFile), "the model received the typed file other than once")
	require.NotContains(t, bodies[0], pastedFile, "a reference in pasted text added its file")
	require.NotContains(t, bodies[0], outsideFile, "a reference outside the workspace added its file")
}

// What the main agent tells a running subagent starts a new run, because a running Claude Code would take it as a person's words.
func TestNativeClaudeAgentDirectionToASubagentAddsNoFile(t *testing.T) {
	const inside, outside = "workspace-file-contents", "outside-file-contents"
	other := filepath.Join(t.TempDir(), "other.txt")
	require.NoError(t, os.WriteFile(other, []byte(outside), 0600))
	taskID := regexp.MustCompile(`task-\d+`)
	var parents, children atomic.Int32
	started, directed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(directed) })
	rig, ls := workflowRig(t, "claude", func(request workflowRequest) workflowReply {
		if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
			if children.Add(1) == 1 {
				close(started)
				select {
				case <-directed:
				case <-request.Context.Done():
				}
				return workflowReply{Tool: "Bash", Arguments: `{"command":"true"}`}
			}
			assert.Contains(t, request.Body, directionFromMainMarker)
			assert.Contains(t, request.Body, "compare @notes.txt with @"+other)
			assert.NotContains(t, request.Body, "sent a new message while you were working", "the main agent's direction arrived as a person's words")
			assert.NotContains(t, request.Body, inside, "a reference added a file from the workspace")
			assert.NotContains(t, request.Body, outside, "a reference added a file from outside the workspace")
			return workflowReply{Text: "compared"}
		}
		switch parents.Add(1) {
		case 1:
			return workflowReply{Tool: "Task", Arguments: `{"description":"Check","prompt":"look around","background":true}`}
		case 2:
			select {
			case <-started:
			case <-request.Context.Done():
			}
			return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":%q,"background":false}`, taskID.FindString(request.Body), "compare @notes.txt with @"+other)}
		}
		release()
		return workflowReply{Text: "directed"}
	})
	t.Cleanup(release)
	require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "notes.txt"), []byte(inside), 0600))
	drainTurn(t, rig.runner(t, ls.id).RunTurnStreaming(t.Context(), "delegate the check", nil))
	testwait.Within(t, 15*time.Second, "the directed subagent to finish", func() bool { return children.Load() == 2 && !ls.goalBusy() && !ls.agent.PendingSubagentWork() })
}
