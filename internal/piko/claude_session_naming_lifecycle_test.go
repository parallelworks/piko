package piko

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowAutomaticNamingFollowsSessionLifetime(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		for _, action := range []string{"clear", "shutdown"} {
			t.Run(backend+"/"+action, func(t *testing.T) {
				var names atomic.Int32
				var canceled atomic.Bool
				release := make(chan struct{})
				var once sync.Once
				releaseNaming := func() { once.Do(func() { close(release) }) }
				rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
					assert.Equal(t, backend, request.Backend)
					if !strings.Contains(request.Body, namingMarker) {
						return workflowReply{Text: "retained-lifetime-report"}
					}
					if names.Add(1) > 1 {
						assert.Contains(t, request.Body, "fresh-notebook-case")
						assert.NotContains(t, request.Body, "original-scheduler-case")
						return workflowReply{Text: "Fresh notebook session"}
					}
					assert.Contains(t, request.Body, "original-scheduler-case")
					select {
					case <-release:
					case <-request.Context.Done():
						canceled.Store(true)
					}
					return workflowReply{Text: "Old scheduler label"}
				})
				t.Cleanup(releaseNaming)
				ls.agent.labelMu.Lock()
				ls.agent.autoNameAttempted = false
				ls.agent.labelMu.Unlock()
				runner := rig.runner(t, ls.id)
				drainTurn(t, runner.RunTurnStreaming(t.Context(), "Investigate original-scheduler-case", nil))
				awaitTurnsSettled(t, ls)
				testwait.For(t, "the original naming request to start", func() bool { return names.Load() == 1 })
				oldID := ls.id
				if action == "shutdown" {
					rig.server.shutdownAll("other")
					require.False(t, namingAttempted(ls.agent))
					testwait.For(t, "the naming model connection to close", canceled.Load)
					ls.agent.nameSession(t.Context(), "Do not relaunch after daemon shutdown")
					require.False(t, namingAttempted(ls.agent))
					require.EqualValues(t, 1, names.Load())
					require.Empty(t, autoNameOf(ls.agent))
					input, output := ls.agent.UsageTokens()
					require.EqualValues(t, 20, input+output)
					return
				}
				_, err := runner.HandleSlashCommand(t.Context(), "clear", "")
				require.NoError(t, err)
				require.NotEqual(t, oldID, runner.SessionId())
				ls = rig.server.get(runner.SessionId())
				require.Empty(t, autoNameOf(ls.agent))
				drainTurn(t, runner.RunTurnStreaming(t.Context(), "Investigate fresh-notebook-case", nil))
				awaitTurnsSettled(t, ls)
				header := awaitHeader(t, ls.id)
				require.Equal(t, "Fresh notebook session", header.AutoName)
				releaseNaming()
				ls.agent.naming.Wait()
				require.Equal(t, "Fresh notebook session", autoNameOf(ls.agent))
				require.EqualValues(t, 2, names.Load())
				old, _, _, err := LoadSession(oldID)
				require.NoError(t, err)
				require.Empty(t, old.AutoName)
				require.Len(t, old.usageRecords, 2)
				for _, record := range old.usageRecords {
					require.Equal(t, oldID, record.SessionID)
					require.EqualValues(t, 20, record.Usage.PromptTokens+record.Usage.CompletionTokens)
				}
				input, output := ls.agent.UsageTokens()
				require.EqualValues(t, 40, input+output)
				history := dropLeadingSystem(ls.agent.snapshotMessages())
				require.Len(t, history, 2)
				for _, message := range history {
					assert.NotContains(t, chatcontent.Text(message.Content), "original-scheduler-case")
					assert.NotContains(t, chatcontent.Text(message.Content), "Old scheduler label")
				}
			})
		}
	}
}
