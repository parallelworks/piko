package piko

import (
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowAutomaticSessionNamingPersistsAcrossRestart(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns, names atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				assert.Equal(t, backend, request.Backend)
				if strings.Contains(request.Body, namingMarker) {
					names.Add(1)
					assert.Contains(t, request.Body, "scheduler loses the task owner after reconnect")
					assert.NotContains(t, request.Body, "retained-scheduler-report")
					return workflowReply{Text: "Scheduler task ownership"}
				}
				turns.Add(1)
				assert.NotContains(t, request.Body, "Scheduler task ownership")
				return workflowReply{Text: "retained-scheduler-report"}
			})
			ls.agent.labelMu.Lock()
			ls.agent.autoNameAttempted = false
			ls.agent.labelMu.Unlock()
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "The scheduler loses the task owner after reconnect; investigate its retained state", nil))
			awaitTurnsSettled(t, ls)
			require.True(t, namingAttempted(ls.agent), "the turn never scheduled automatic session naming")
			header := awaitHeader(t, ls.id)
			require.Equal(t, "Scheduler task ownership", header.AutoName)
			require.Equal(t, "Scheduler task ownership", autoNameOf(ls.agent))
			require.EqualValues(t, 1, names.Load())
			require.Equal(t, "The scheduler loses the task owner after reconnect; investigate its retained state", ls.agent.firstConversationRequest())
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Continue the retained investigation", nil))
			awaitTurnsSettled(t, ls)
			ls.agent.naming.Wait()
			require.EqualValues(t, 1, names.Load())
			runner.Close()
			rig.server.shutdownAll("other")
			restarted := newAppServer(t.Context(), rig.sdk, "test")
			t.Cleanup(func() { restarted.shutdownAll("other") })
			ls, err := restarted.ensureLive(ls.id, rig.ws, false)
			require.NoError(t, err)
			skipModelMetadata(ls.agent)
			require.Equal(t, "Scheduler task ownership", autoNameOf(ls.agent))
			_, err = ls.submit(turnPrompt{text: "Continue after restarting the daemon", turnId: newTurnId()})
			require.NoError(t, err)
			awaitTurnsSettled(t, ls)
			ls.agent.naming.Wait()
			require.EqualValues(t, 1, names.Load())
			require.EqualValues(t, 3, turns.Load())
			messages := dropLeadingSystem(ls.agent.snapshotMessages())
			require.Len(t, messages, 6)
			for _, message := range messages {
				assert.NotContains(t, chatcontent.Text(message.Content), "Scheduler task ownership")
			}
			testwait.For(t, "naming and turn usage to be recorded", func() bool {
				input, output := ls.agent.UsageTokens()
				return input+output == 80
			})
		})
	}
}

func TestWorkflowAutomaticNamingYieldsToManualName(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var names atomic.Int32
			release := make(chan struct{})
			var once sync.Once
			releaseNaming := func() { once.Do(func() { close(release) }) }
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				assert.Equal(t, backend, request.Backend)
				if strings.Contains(request.Body, namingMarker) {
					names.Add(1)
					select {
					case <-release:
					case <-request.Context.Done():
					}
					return workflowReply{Text: "Late automatic scheduler label"}
				}
				return workflowReply{Text: "retained-scheduler-report"}
			})
			t.Cleanup(releaseNaming)
			ls.agent.labelMu.Lock()
			ls.agent.autoNameAttempted = false
			ls.agent.labelMu.Unlock()
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Investigate the scheduler ownership after reconnect", nil))
			awaitTurnsSettled(t, ls)
			require.True(t, namingAttempted(ls.agent), "the turn never scheduled automatic session naming")
			testwait.For(t, "the naming request to reach the model", func() bool { return names.Load() == 1 })
			_, err := runner.HandleSlashCommand(t.Context(), "rename", "My scheduler work")
			require.NoError(t, err)
			releaseNaming()
			ls.agent.naming.Wait()
			name, automatic := ls.agent.sessionLabels()
			require.Equal(t, "My scheduler work", name)
			require.Empty(t, automatic)
			header, _, _, err := LoadSession(ls.id)
			require.NoError(t, err)
			require.Equal(t, "My scheduler work", header.Name)
			require.Empty(t, header.AutoName)
			require.Len(t, dropLeadingSystem(ls.agent.snapshotMessages()), 2)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 40, input+output)
		})
	}
}

func TestWorkflowAutomaticNamingRetriesWithConversationOpener(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			setAutoNameRetryDelays(t, 0, 0)
			failed := int32(len(autoNameRetryDelays) + 1)
			var names, turns atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				assert.Equal(t, backend, request.Backend)
				if strings.Contains(request.Body, namingMarker) {
					assert.Contains(t, request.Body, "Scheduler ownership is lost after reconnect")
					assert.NotContains(t, request.Body, "Continue this investigation")
					if names.Add(1) <= failed {
						return workflowReply{Status: http.StatusForbidden, Text: "Naming unavailable"}
					}
					return workflowReply{Text: "Scheduler ownership"}
				}
				turns.Add(1)
				return workflowReply{Text: "retained-scheduler-report"}
			})
			ls.agent.labelMu.Lock()
			ls.agent.autoNameAttempted = false
			ls.agent.labelMu.Unlock()
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Scheduler ownership is lost after reconnect", nil))
			awaitTurnsSettled(t, ls)
			require.EqualValues(t, 1, turns.Load())
			// Failed helpers clear their latch, so use the observed request to distinguish a missing launch.
			testwait.For(t, "the failed naming requests to finish", func() bool {
				return names.Load() == failed && !namingAttempted(ls.agent)
			})
			require.Empty(t, autoNameOf(ls.agent))
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Continue this investigation", nil))
			awaitTurnsSettled(t, ls)
			header := awaitHeader(t, ls.id)
			require.Equal(t, "Scheduler ownership", header.AutoName)
			require.Equal(t, failed+1, names.Load())
			require.EqualValues(t, 2, turns.Load())
			require.Len(t, dropLeadingSystem(ls.agent.snapshotMessages()), 4)
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 60, input+output)
		})
	}
}
