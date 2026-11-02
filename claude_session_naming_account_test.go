package code

import (
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/testwait"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowAutomaticNamingCapturesSelectedClaudeAccount(t *testing.T) {
	var names, turns atomic.Int32
	release := make(chan struct{})
	var once sync.Once
	releaseNaming := func() { once.Do(func() { close(release) }) }
	rig, ls := workflowRig(t, "claude", func(request workflowRequest) workflowReply {
		assert.Equal(t, "claude", request.Backend)
		if strings.Contains(request.Body, namingMarker) {
			assert.Contains(t, request.Body, "Account ownership across scheduler reconnect")
			assert.NotContains(t, request.Body, "Continue with the selected account")
			if names.Add(1) == 1 {
				assert.Equal(t, "first", filepath.Base(request.Profile))
				select {
				case <-release:
				case <-request.Context.Done():
				}
				return workflowReply{Status: http.StatusForbidden, Text: "Original account naming unavailable"}
			}
			assert.Equal(t, "second", filepath.Base(request.Profile))
			return workflowReply{Text: "Scheduler account ownership"}
		}
		if turns.Add(1) == 1 {
			assert.Equal(t, "first", filepath.Base(request.Profile))
		} else {
			assert.Equal(t, "second", filepath.Base(request.Profile))
			assert.Contains(t, request.Body, "retained-account-report")
		}
		return workflowReply{Text: "retained-account-report"}
	}, func(_ *clientTestRig, request *serverapi.CreateSessionRequest) {
		for _, account := range []string{"first", "second"} {
			_, err := claudecode.AccountConfig(account, true)
			require.NoError(t, err)
		}
		request.ClaudeAccount = "first"
	})
	t.Cleanup(releaseNaming)
	ls.agent.labelMu.Lock()
	ls.agent.autoNameAttempted = false
	ls.agent.labelMu.Unlock()
	runner := rig.runner(t, ls.id)
	drainTurn(t, runner.RunTurnStreaming(t.Context(), "Account ownership across scheduler reconnect", nil))
	awaitTurnsSettled(t, ls)
	testwait.For(t, "the original profile's naming request to start", func() bool { return names.Load() == 1 })
	require.NoError(t, runner.SelectClaudeAccount(t.Context(), "second"))
	require.Equal(t, "second", ls.agent.ClaudeAccount())
	releaseNaming()
	testwait.For(t, "the original naming attempt to fail", func() bool { return !namingAttempted(ls.agent) })
	drainTurn(t, runner.RunTurnStreaming(t.Context(), "Continue with the selected account", nil))
	awaitTurnsSettled(t, ls)
	header := awaitHeader(t, ls.id)
	require.Equal(t, "Scheduler account ownership", header.AutoName)
	require.EqualValues(t, 2, names.Load())
	require.EqualValues(t, 2, turns.Load())
	require.Len(t, dropLeadingSystem(ls.agent.snapshotMessages()), 4)
	input, output := ls.agent.UsageTokens()
	require.EqualValues(t, 60, input+output)
}
