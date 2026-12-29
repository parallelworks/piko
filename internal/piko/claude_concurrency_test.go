package piko

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

// A read-only call's result that Claude Code passes on ahead of an earlier read-only call's waits for it; a call
// that isn't read-only, such as a delegated task whose result comes once it ends, never holds one up.
func TestClaudeResultsJoinInTheOrderTheCallsWereMade(t *testing.T) {
	order := []string{"task", "a", "b", "c"}
	concurrent := map[string]bool{"a": true, "b": true, "c": true}
	recorded := map[string]bool{}
	var got []string
	results := &claudeResultOrder{
		waits: func(id string) (string, bool) {
			return waitsOnEarlierCall(order, id, recorded, func(earlier string) bool { return concurrent[earlier] })
		},
		record: func(h claudeHeldResult) {
			recorded[h.block.ToolUseID] = true
			got = append(got, h.block.ToolUseID)
		},
	}
	add := func(id string) { results.add(claudeHeldResult{block: claudecode.Block{ToolUseID: id}}) }

	add("c")
	add("b")
	require.Empty(t, got, "b and c waited for a")
	add("a")
	require.Equal(t, []string{"a", "b", "c"}, got, "the task still running held up none of them")

	recorded, got = map[string]bool{}, nil
	add("c")
	add("b")
	var unanswered []string
	results.flush(func(id string) {
		unanswered = append(unanswered, id)
		results.record(claudeHeldResult{block: claudecode.Block{ToolUseID: id}})
	})
	require.Equal(t, []string{"a"}, unanswered, "only the call that never answered is closed")
	require.Equal(t, []string{"a", "b", "c"}, got, "a stream that ended still records what waited, each after its call's")
}

func claudeToolNamed(t *testing.T, tools []claudecode.Tool, name string) claudecode.Tool {
	t.Helper()
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("%s is absent from the bridge", name)
	return claudecode.Tool{}
}

// Through Claude Code, read-only calls run together and say so with their readOnlyHint; any other call runs alone.
func TestClaudeReadOnlyCallsRunTogether(t *testing.T) {
	bStarted := make(chan struct{})
	a := dispatchTestAgent(t, ToolRegistryConfig{ExtraTools: []ToolImpl{
		overlapTool{name: "ReadA", await: bStarted, within: 5 * time.Second},
		overlapTool{name: "ReadB", started: bStarted},
		echoTool{},
	}})
	a.fixedSystemPrompt = "test instructions"
	tools := a.claudeConfig(t.Context()).MCPTools
	require.True(t, claudeToolNamed(t, tools, "ReadA").ReadOnly)
	require.False(t, claudeToolNamed(t, tools, "Echo").ReadOnly)

	got := make(chan string, 1)
	go func() {
		result, _ := claudeToolNamed(t, tools, "ReadA").Execute(t.Context(), claudecode.ToolRequest{ID: "a", Input: json.RawMessage(`{}`)})
		got <- result.Text
	}()
	_, err := claudeToolNamed(t, tools, "ReadB").Execute(t.Context(), claudecode.ToolRequest{ID: "b", Input: json.RawMessage(`{}`)})
	require.NoError(t, err)
	require.Equal(t, "ReadA ran alongside", <-got)
}

// Through Claude Code too, a call that stops the turn cuts the read-only calls running alongside it.
func TestClaudeACallThatStopsTheTurnCutsTheCallsAlongsideIt(t *testing.T) {
	declining := make(chan struct{})
	a := dispatchTestAgent(t, ToolRegistryConfig{ExtraTools: []ToolImpl{
		overlapTool{name: "Wait", run: func(ctx context.Context) (string, error) {
			close(declining)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(5 * time.Second):
				return "never cut", nil
			}
		}},
		overlapTool{name: "Decline", run: func(context.Context) (string, error) {
			<-declining
			return "", &approval.Rejection{}
		}},
	}})
	a.fixedSystemPrompt = "test instructions"
	tools := a.claudeConfig(t.Context()).MCPTools

	got := make(chan claudecode.ToolResult, 1)
	go func() {
		result, _ := claudeToolNamed(t, tools, "Wait").Execute(t.Context(), claudecode.ToolRequest{ID: "w", Input: json.RawMessage(`{}`)})
		got <- result
	}()
	declined, err := claudeToolNamed(t, tools, "Decline").Execute(t.Context(), claudecode.ToolRequest{ID: "d", Input: json.RawMessage(`{}`)})
	require.NoError(t, err)
	require.True(t, declined.EndTurn)
	cut := <-got
	require.Equal(t, serverapi.RejectedToolUse(""), cut.Text)
	require.False(t, cut.EndTurn)
}

// Claude Code passes on the second read's result first, so it shows first, while the
// conversation records the results in the order the calls were made, which the model reads them in.
func TestClaudeReadsThatFinishOutOfOrderShowFirstAndJoinInOrder(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_SHARED_CALLS", `[{"name":"ReadFile","input":{"path":"a.txt"}},{"name":"ReadFile","input":{"path":"b.txt"}}]`)
	t.Setenv("PW_CLAUDE_RESULTS_REVERSED", "1")
	require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "a.txt"), []byte("alpha-marker"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "b.txt"), []byte("beta-marker"), 0600))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", PermissionMode: "accept-edits"}, false, false)
	require.NoError(t, err)

	var starts, ends []string
	for message := range rig.runner(t, ls.id).RunTurnStreaming(t.Context(), "read both files", nil) {
		event, ok := message.(wireEvent)
		if !ok {
			continue
		}
		require.NotEqual(t, "error", event.GetType(), "%s", event.GetContent())
		switch event.GetType() {
		case "tool_start":
			starts = append(starts, event.GetCallID())
		case "tool_end":
			ends = append(ends, event.GetCallID())
		}
	}
	awaitTurnsSettled(t, ls)

	require.Len(t, starts, 2)
	require.Equal(t, []string{starts[1], starts[0]}, ends, "the second result waited for the first to show")
	var results []string
	for _, message := range ls.agent.Messages() {
		if message.Role == "tool" && message.ToolCallID != nil {
			results = append(results, *message.ToolCallID)
		}
	}
	require.Equal(t, starts, results)
}

// A call that may overlap waits only for earlier calls that may not; any other call waits for every earlier call; and a
// call that ends without running, refused at its hook, releases the calls after it.
func TestClaudeCallsRunInTheOrderTheReplyMadeThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newClaudeCallOrder()
		o.declare("read1", true)
		o.declare("write", false)
		o.declare("read2", true)
		o.declare("read3", true)
		ready := map[string]chan struct{}{}
		ids := []string{"read1", "write", "read2", "read3"}
		for _, id := range ids {
			ready[id] = make(chan struct{})
		}
		for _, id := range ids {
			go func() {
				if o.wait(t.Context(), id, o.overlaps(id)) == nil {
					close(ready[id])
				}
			}()
		}
		synctest.Wait()
		isReady := func(id string) bool {
			select {
			case <-ready[id]:
				return true
			default:
				return false
			}
		}
		require.True(t, isReady("read1"))
		require.False(t, isReady("write"), "a write ran beside an earlier read")
		o.finish("read1")
		synctest.Wait()
		require.True(t, isReady("write"))
		require.False(t, isReady("read2"), "a read ran beside an earlier write")
		o.finish("write")
		synctest.Wait()
		require.True(t, isReady("read2") && isReady("read3"), "reads after the write didn't run together")
	})
}

// Through Claude Code, a read the reply made after a write waits for the write, though both are marked to overlap.
func TestClaudeAReadWaitsForAnEarlierWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var events []string
		note := func(s string) {
			mu.Lock()
			events = append(events, s)
			mu.Unlock()
		}
		release := make(chan struct{})
		a := dispatchTestAgent(t, ToolRegistryConfig{ExtraTools: []ToolImpl{
			stubTool{name: "Write", run: func(context.Context) (string, error) {
				note("write started")
				<-release
				note("write ended")
				return "wrote", nil
			}},
			overlapTool{name: "Read", run: func(context.Context) (string, error) {
				note("read")
				return "read", nil
			}},
		}})
		a.fixedSystemPrompt = "test instructions"
		order := newClaudeCallOrder()
		order.declare("w", false)
		order.declare("r", true)
		tools := a.claudeConfigWithTools(t.Context(), nil, order).MCPTools

		go func() {
			_, _ = claudeToolNamed(t, tools, "Read").Execute(t.Context(), claudecode.ToolRequest{ID: "r", Input: json.RawMessage(`{}`)})
		}()
		synctest.Wait()
		go func() {
			_, _ = claudeToolNamed(t, tools, "Write").Execute(t.Context(), claudecode.ToolRequest{ID: "w", Input: json.RawMessage(`{}`)})
		}()
		synctest.Wait()
		close(release)
		synctest.Wait()

		require.Equal(t, []string{"write started", "write ended", "read"}, events)
	})
}

// A shell command marks the bridge's Bash tool to overlap, so Claude Code may run an inspection beside reads.
func TestClaudeBashMayOverlap(t *testing.T) {
	a := dispatchTestAgent(t, ToolRegistryConfig{})
	a.fixedSystemPrompt = "test instructions"
	tools := a.claudeConfig(t.Context()).MCPTools
	require.True(t, claudeToolNamed(t, tools, "Bash").ReadOnly)
	require.False(t, claudeToolNamed(t, tools, "EditFile").ReadOnly)
}
