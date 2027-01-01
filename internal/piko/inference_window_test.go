package piko

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/inference"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// A discovered endpoint model's session sizes its context by the window the
// server reports in its catalog, not the 128k default; an override saved on
// the host still wins, and a model the server reports none for stays on the
// default.
func TestEndpointSessionUsesTheReportedContextWindow(t *testing.T) {
	setTestHome(t)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"big","context_length":1000000},{"id":"pinned","context_length":1000000},{"id":"quiet"}]}`)
	}))
	defer endpoint.Close()
	require.NoError(t, inference.Add("gw", inference.Endpoint{URL: endpoint.URL + "/v1", ModelOverrides: map[string]inference.Model{"pinned": {ContextWindow: new(int64(200000))}}}))
	for model, want := range map[string]int64{"big": 1000000, "pinned": 200000, "quiet": 0} {
		agent := NewAgent(AgentConfig{Client: parallelworks.NewClient(""), Model: "inference-server/gw/" + model, Workspace: t.TempDir()})
		agent.ensureModelMetadata(t.Context())
		require.Equal(t, want, agent.platformContextWindow(), model)
		agent.usage.mu.Lock()
		limit, estimated := agent.usage.contextLimit, agent.usage.contextLimitEstimated
		agent.usage.mu.Unlock()
		require.Equal(t, ContextWindowFor(want), limit, model)
		require.Equal(t, want == 0, estimated, model)
		require.NoError(t, agent.Close(t.Context()))
	}
}

// An endpoint whose catalog cannot be read does not hold the session up for
// long: its window stays unknown and the turn goes on.
func TestEndpointSessionWithoutACatalogStaysOnTheDefault(t *testing.T) {
	setTestHome(t)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer endpoint.Close()
	require.NoError(t, inference.Add("down", inference.Endpoint{URL: endpoint.URL + "/v1"}))
	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient(""), Model: "inference-server/down/coder", Workspace: t.TempDir()})
	defer agent.Close(t.Context())
	start := time.Now()
	agent.ensureModelMetadata(t.Context())
	require.Less(t, time.Since(start), 2*time.Second)
	require.Equal(t, int64(0), agent.platformContextWindow())
}

// A server that answers its catalog late holds a session's first turn up
// for catalogWait at most, and that session keeps the default; the read
// goes on, so a session started after it has the window.
func TestASlowCatalogHoldsTheFirstTurnUpForCatalogWaitAtMost(t *testing.T) {
	setTestHome(t)
	held := make(chan struct{})
	answer := sync.OnceFunc(func() { close(held) })
	var reads atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		select {
		case <-held:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"big","context_length":1000000}]}`)
	}))
	defer endpoint.Close()
	defer answer()
	require.NoError(t, inference.Add("slow", inference.Endpoint{URL: endpoint.URL + "/v1"}))
	first := NewAgent(AgentConfig{Client: parallelworks.NewClient(""), Model: "inference-server/slow/big", Workspace: t.TempDir()})
	defer first.Close(t.Context())
	start := time.Now()
	first.ensureModelMetadata(t.Context())
	require.Less(t, time.Since(start), catalogWait+500*time.Millisecond)
	require.Equal(t, int64(0), first.platformContextWindow())

	// The second session joins the read the first one left running.
	answer()
	second := NewAgent(AgentConfig{Client: parallelworks.NewClient(""), Model: "inference-server/slow/big", Workspace: t.TempDir()})
	defer second.Close(t.Context())
	second.ensureModelMetadata(t.Context())
	require.Equal(t, int64(1000000), second.platformContextWindow())
	require.Equal(t, int32(1), reads.Load())
}
