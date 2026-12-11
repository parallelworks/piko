package code

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/stretchr/testify/require"
)

type subagentSlotWaitContext struct {
	context.Context
	reached chan struct{}
	once    sync.Once
}

func (c *subagentSlotWaitContext) Done() <-chan struct{} {
	// The slot select evaluates Done after the spawn captures its epoch.
	c.once.Do(func() { close(c.reached) })
	return c.Context.Done()
}

func TestCanceledSubagentCannotReserveASlot(t *testing.T) {
	for _, model := range []string{"o:p/m", "claude-code/haiku"} {
		t.Run(model, func(t *testing.T) {
			setTestHome(t)
			root := NewAgent(AgentConfig{Workspace: t.TempDir(), Model: model, Mode: permissions.ModeBypass})
			t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err := root.runSubagentBlocking(ctx, SubagentRequest{ID: "task-cancelled", Prompt: "must not start"})
			require.ErrorIs(t, err, context.Canceled)
			require.Zero(t, root.subagentsSpawned)
			require.Empty(t, root.Subagents())
		})
	}
}

func TestStaleBackgroundRegistrationCancelsItsWork(t *testing.T) {
	root := &Agent{}
	epoch := root.currentSubagentEpoch()
	root.ClearSubagents(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	root.registerBackgroundRun("task-stale", func() {
		cancel()
		_ = root.Subagents()
	}, epoch)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.Empty(t, root.backgroundRuns)
	require.Empty(t, root.subagentCancels)
}

func TestQueuedSubagentCannotSpendClearedConversationBudget(t *testing.T) {
	for _, model := range []string{"o:p/m", "claude-code/haiku"} {
		t.Run(model, func(t *testing.T) {
			setTestHome(t)
			installClaudeTestBinary(t)
			policy := orgSettingsServer(t, http.StatusOK, `{"settings":{"disableClaudeCode":false}}`)
			root := NewAgent(AgentConfig{Client: policy, Workspace: t.TempDir(), Model: model, Mode: permissions.ModeBypass})
			t.Cleanup(func() { require.NoError(t, root.Close(t.Context())) })
			root.SetSubagentConcurrency(1)
			root.subagentsMu.Lock()
			slots := root.subagentSlots
			root.subagentsMu.Unlock()
			slots <- struct{}{}
			var released sync.Once
			releaseSlot := func() { released.Do(func() { <-slots }) }
			ctx, cancel := context.WithCancel(t.Context())
			queued := &subagentSlotWaitContext{Context: ctx, reached: make(chan struct{})}
			finished := make(chan struct{})
			var runErr error
			go func() {
				_, runErr = root.runSubagentBlocking(queued, SubagentRequest{ID: "task-queued", Description: "Queued work", Prompt: "must not enter the next conversation"})
				close(finished)
			}()
			t.Cleanup(func() {
				cancel()
				select {
				case <-finished:
				case <-time.After(5 * time.Second):
					t.Error("the queued spawn did not stop")
				}
				releaseSlot()
			})
			testwait.Within(t, 5*time.Second, "the old spawn to enter its slot select", func() bool {
				select {
				case <-queued.reached:
					return true
				default:
					return false
				}
			})
			root.ClearSubagents(t.Context())
			releaseSlot()
			testwait.Within(t, 5*time.Second, "the stale spawn to be refused", func() bool {
				select {
				case <-finished:
					return true
				default:
					return false
				}
			})
			require.ErrorContains(t, runErr, "session was cleared")
			root.subagentsMu.Lock()
			spawned := root.subagentsSpawned
			root.subagentsMu.Unlock()
			require.Zero(t, spawned, "an old queued spawn consumed the cleared conversation's budget")
			require.Empty(t, root.Subagents())
		})
	}
}
