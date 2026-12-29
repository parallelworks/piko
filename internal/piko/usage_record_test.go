package piko

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/inference"
	"github.com/parallelworks/piko/internal/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func usageTestAgent(t *testing.T, id string, handler http.Handler) *Agent {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	a := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(server.URL), Model: "me:test/model", SessionId: id,
		Workspace: t.TempDir(), Mode: permissions.ModeReadOnly, DisableTools: true, MaxSubagentDepth: 3,
	})
	a.modelMetadataLoaded = true
	suppressAutoName(a)
	a.usage.SetPricing(map[string]ModelPricing{a.Model(): {InputPerToken: 1, OutputPerToken: 2, CachedInputPerToken: new(0.1)}})
	return a
}

func usageTestResponse(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":10,\"total_tokens\":110,\"prompt_tokens_details\":{\"cached_tokens\":80}}}\n\ndata: [DONE]\n\n")
}

func resumeUsageTestAgent(t *testing.T, a *Agent, id string) *Session {
	t.Helper()
	session, messages, activations, err := LoadSession(id)
	require.NoError(t, err)
	a.ResumeLoadedSession(t.Context(), session, messages, activations)
	suppressAutoName(a)
	return session
}

func TestUsagePersistenceAcrossResumeAndCompaction(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	a := usageTestAgent(t, id, http.HandlerFunc(usageTestResponse))
	_, err := a.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	assert.InDelta(t, 48, a.usage.EstimateCost(), 1e-9)

	session, _, _, err := LoadSession(id)
	require.NoError(t, err)
	require.Len(t, session.usageRecords, 1)
	record := session.usageRecords[0]
	assert.NotEmpty(t, record.RequestID)
	assert.Equal(t, id, record.SessionID)
	assert.Equal(t, "me:test/model", record.Model)
	assert.Equal(t, "conversation", record.Purpose)
	assert.False(t, record.Estimated)
	require.NotNil(t, record.Pricing)
	require.NotNil(t, record.Pricing.CachedInputPerToken)
	assert.InDelta(t, 0.1, *record.Pricing.CachedInputPerToken, 1e-9)

	PersistCompaction(id, []parallelworks.ChatMessage{{Role: "user", Content: "summary"}}, SessionCompaction{Summary: "summary", OriginalCount: 2}, nil)
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	require.NoError(t, appendJSONL(path, SessionMessage{Type: "usage", Usage: &record, Timestamp: time.Now()}))
	require.NoError(t, SaveSession(session))

	resumed := usageTestAgent(t, id, http.HandlerFunc(usageTestResponse))
	resumed.usage.SetPricing(map[string]ModelPricing{a.Model(): {InputPerToken: 100, OutputPerToken: 100}})
	loaded := resumeUsageTestAgent(t, resumed, id)
	require.Len(t, loaded.usageRecords, 1, "duplicate request IDs must not be counted twice")
	assert.Equal(t, int64(100), resumed.usage.TotalInputTokens)
	assert.Equal(t, int64(10), resumed.usage.TotalOutputTokens)
	assert.Equal(t, int64(80), resumed.usage.TotalCachedTokens)
	assert.InDelta(t, 48, resumed.usage.EstimateCost(), 1e-9, "historical rates survive price changes")
	assert.Equal(t, 1, resumed.usage.Turns)
	assert.NotContains(t, usageSummary(resumed.usage.Report()), "unavailable")
	assert.Equal(t, estimateMessagesTokens(resumed.Messages()), resumed.usage.LiveContextTokens())

	_, err = resumed.RunTurn(t.Context(), "continue")
	require.NoError(t, err)
	assert.Equal(t, int64(200), resumed.usage.TotalInputTokens)
	assert.InDelta(t, 11048, resumed.usage.EstimateCost(), 1e-9)
	resumeUsageTestAgent(t, resumed, id)
	assert.Equal(t, int64(200), resumed.usage.TotalInputTokens, "resuming twice must not double totals")
	assert.InDelta(t, 11048, resumed.usage.EstimateCost(), 1e-9)
}

func TestUsagePersistenceIncludesRetriedAndInterruptedRequests(t *testing.T) {
	setTestHome(t)
	withoutRetryDelay(t)
	requests := 0
	a := usageTestAgent(t, NewSessionId(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial answer\"}}]}\n\n")
			return
		}
		usageTestResponse(w, r)
	}))
	a.onRetract = func(string) bool { return true }
	_, err := a.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	session, _, _, err := LoadSession(a.sessionId)
	require.NoError(t, err)
	require.Len(t, session.usageRecords, 2)
	assert.True(t, session.usageRecords[0].Estimated)
	assert.Positive(t, session.usageRecords[0].Usage.CompletionTokens)
	assert.False(t, session.usageRecords[1].Estimated)
	before := usageSummary(a.usage.Report())
	resumeUsageTestAgent(t, a, a.sessionId)
	assert.Equal(t, before, usageSummary(a.usage.Report()))
}

func TestUsagePersistenceIncludesAuxiliaryRequests(t *testing.T) {
	setTestHome(t)
	a := usageTestAgent(t, NewSessionId(), http.HandlerFunc(usageTestResponse))
	a.SetSystemPrompt("system")
	_, err := a.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	live := a.usage.LiveContextTokens()
	_, err = a.generateName(t.Context(), "a request to name", a.usageRecorder(t.Context(), "naming"))
	require.NoError(t, err)
	_, err = (promptCompleter{a}).Complete(t.Context(), "", "is it done?")
	require.NoError(t, err)
	assert.Equal(t, live, a.usage.LiveContextTokens())

	for range 6 {
		a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: strings.Repeat("old conversation ", 50)})
		a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "some work"})
	}
	_, compacted, err := a.compactConversation(t.Context(), "manual", "")
	require.NoError(t, err)
	require.True(t, compacted)
	session, _, _, err := LoadSession(a.sessionId)
	require.NoError(t, err)
	var purposes []string
	for _, record := range session.usageRecords {
		purposes = append(purposes, record.Purpose)
	}
	assert.Equal(t, []string{"conversation", "naming", "hook", "compaction"}, purposes)
	before := usageSummary(a.usage.Report())
	resumeUsageTestAgent(t, a, a.sessionId)
	assert.Equal(t, before, usageSummary(a.usage.Report()))
}

func TestUsagePersistenceKeepsLateNamingOnOriginalSession(t *testing.T) {
	setTestHome(t)
	a := usageTestAgent(t, NewSessionId(), http.HandlerFunc(usageTestResponse))
	oldID := a.sessionId
	recorder := a.usageRecorder(t.Context(), "naming")
	_, err := clearConversation(t.Context(), a, NewSessionId(), nil)
	require.NoError(t, err)
	recorder.record(a.Model(), inference.Result{Usage: &parallelworks.Usage{PromptTokens: 40, CompletionTokens: 4}}, nil, nil)
	assert.Zero(t, a.usage.TotalInputTokens)
	old, _, _, err := LoadSession(oldID)
	require.NoError(t, err)
	require.Len(t, old.usageRecords, 1)
	assert.Equal(t, "naming", old.usageRecords[0].Purpose)
	resumeUsageTestAgent(t, a, oldID)
	assert.Equal(t, int64(40), a.usage.TotalInputTokens)

	recorder = a.usageRecorder(t.Context(), "naming")
	resumeUsageTestAgent(t, a, oldID)
	recorder.record(a.Model(), inference.Result{Usage: &parallelworks.Usage{PromptTokens: 10}}, nil, nil)
	assert.Equal(t, int64(50), a.usage.TotalInputTokens)
}

func TestUsagePersistenceRestoresSubagentsWithoutDoubleCounting(t *testing.T) {
	setTestHome(t)
	a := usageTestAgent(t, NewSessionId(), http.HandlerFunc(usageTestResponse))
	_, err := a.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	_, _, err = a.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Description: "inspect", Prompt: "hello"})
	require.NoError(t, err)
	child := a.Subagent("task-1")
	require.NotNil(t, child)
	_, _, err = child.runSubagent(t.Context(), SubagentRequest{ID: "task-2", Description: "nested inspect", Prompt: "hello"})
	require.NoError(t, err)
	assert.Equal(t, int64(300), a.usage.TotalInputTokens)
	assert.Equal(t, 1, a.usage.Turns)
	assert.InDelta(t, 144, a.usage.EstimateCost(), 1e-9)
	before := usageSummary(a.usage.Report())
	a.updateSessionHeader(func(s *Session) { s.Goal = &SessionGoal{Condition: "finish", State: "active"} })
	resumeUsageTestAgent(t, a, a.sessionId)
	assert.Equal(t, before, usageSummary(a.usage.Report()))
	assert.Equal(t, int64(300), a.goal.baseIn)
	child = a.Subagent("task-1")
	require.NotNil(t, child)
	assert.Equal(t, int64(200), child.usage.TotalInputTokens)
	assert.Equal(t, int64(100), a.usage.ownInput)
	child.wake()
	assert.Equal(t, int64(300), a.usage.TotalInputTokens)
	_, _, err = a.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Resume: true, Prompt: "hello"})
	require.NoError(t, err)
	assert.Equal(t, int64(400), a.usage.TotalInputTokens)
	resumeUsageTestAgent(t, a, a.sessionId)
	assert.Equal(t, int64(400), a.usage.TotalInputTokens)

	fork, err := forkSavedSession(a.sessionId, "")
	require.NoError(t, err)
	forkID := fork.Id
	resumeUsageTestAgent(t, a, forkID)
	assert.Zero(t, a.usage.TotalInputTokens, "forks inherit history, not spend")
	assert.NotContains(t, usageSummary(a.usage.Report()), "unavailable")
	forkChild := a.Subagent("task-1")
	require.NotNil(t, forkChild)
	assert.Zero(t, forkChild.usage.TotalInputTokens)
	assert.NotContains(t, usageSummary(forkChild.usage.Report()), "unavailable")
	_, _, err = a.runSubagent(t.Context(), SubagentRequest{ID: "task-1", Resume: true, Prompt: "hello"})
	require.NoError(t, err)
	assert.Equal(t, int64(100), a.usage.TotalInputTokens)
	resumeUsageTestAgent(t, a, forkID)
	assert.Equal(t, int64(100), a.usage.TotalInputTokens)
}

func TestUsagePersistenceLegacySessionsAreIncomplete(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "me:test/model"}))
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "old work"}, ""))
	a := usageTestAgent(t, id, http.HandlerFunc(usageTestResponse))
	resumeUsageTestAgent(t, a, id)
	assert.Contains(t, usageSummary(a.usage.Report()), "Historical usage is unavailable")
	_, err := a.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	resumeUsageTestAgent(t, a, id)
	assert.Contains(t, usageSummary(a.usage.Report()), "Historical usage is unavailable")
	assert.Equal(t, int64(100), a.usage.TotalInputTokens)
	_, err = clearConversation(t.Context(), a, NewSessionId(), nil)
	require.NoError(t, err)
	assert.NotContains(t, usageSummary(a.usage.Report()), "unavailable")
}

func TestUsagePersistenceRecordsAreNotSentToModel(t *testing.T) {
	setTestHome(t)
	a := usageTestAgent(t, NewSessionId(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		assert.NotContains(t, string(body), "request_id")
		assert.NotContains(t, string(body), "input_per_token")
		usageTestResponse(w, r)
	}))
	_, err := a.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	resumeUsageTestAgent(t, a, a.sessionId)
	_, err = a.RunTurn(t.Context(), "hello")
	require.NoError(t, err)
	path, err := sessionFilePath(a.sessionId)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		var entry SessionMessage
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		if entry.Type == "usage" {
			assert.False(t, entry.Timestamp.IsZero())
		}
	}
}

func TestUsagePersistenceIncludesVerificationAgents(t *testing.T) {
	setTestHome(t)
	a := usageTestAgent(t, NewSessionId(), sseHandler(func(body string) (int, string) {
		return http.StatusOK, sseText(`{"ok":true}`)
	}))
	a.usage.SetLiveContextEstimate(123)
	ok, _, err := (agentHookRunner{agent: a}).RunHookAgent(t.Context(), "check the work", "check the work")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, int64(123), a.usage.LiveContextTokens())
	before := usageSummary(a.usage.Report())
	session := resumeUsageTestAgent(t, a, a.sessionId)
	require.Len(t, session.usageRecords, 1)
	assert.Equal(t, "hook_agent", session.usageRecords[0].Purpose)
	assert.Equal(t, before, usageSummary(a.usage.Report()))
}
