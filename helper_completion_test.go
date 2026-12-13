package code

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// helperShape is what a helper request asks of its backend and what it records.
type helperShape struct {
	Model, Effort string
	// Transport is the native endpoint the request went to: completions or responses.
	Transport string
	// Attempts is how many native requests a dropped first connection took.
	Attempts int
	// ClaudeRetries is the CLAUDE_CODE_MAX_RETRIES Claude Code ran with.
	ClaudeRetries string
	Progressed    bool
	Purpose       string
}

var helperSites = []struct {
	name string
	run  func(ctx context.Context, a *Agent, onProgress func()) error
}{
	{name: "compaction", run: func(ctx context.Context, a *Agent, _ func()) error {
		for range 6 {
			a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: strings.Repeat("old conversation ", 50)})
			a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "some work"})
		}
		_, compacted, err := a.compactConversation(ctx, "manual", "")
		if err == nil && !compacted {
			return errors.New("the conversation was not compacted")
		}
		return err
	}},
	{name: "naming", run: func(ctx context.Context, a *Agent, _ func()) error {
		_, err := a.generateName(ctx, "the session lease goes stale", a.usageRecorder(ctx, "naming"))
		return err
	}},
	{name: "prompt hook", run: func(ctx context.Context, a *Agent, onProgress func()) error {
		_, err := promptCompleter{agent: a}.complete(ctx, "", "is it done?", onProgress)
		return err
	}},
}

func lastUsagePurpose(t *testing.T, a *Agent) string {
	t.Helper()
	session, _, _, err := LoadSession(a.sessionId)
	require.NoError(t, err)
	require.NotEmpty(t, session.usageRecords)
	return session.usageRecords[len(session.usageRecords)-1].Purpose
}

func lastJSONLine(t *testing.T, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), v))
}

func TestNativeHelperRequestShapes(t *testing.T) {
	want := map[string]helperShape{
		"compaction":  {Model: "me:test/model", Attempts: 2, Purpose: "compaction"},
		"naming":      {Model: "me:test/model", Effort: "low", Attempts: 2, Purpose: "naming"},
		"prompt hook": {Model: "me:test/model", Attempts: 1, Progressed: true, Purpose: "hook"},
	}
	for _, site := range helperSites {
		for _, responses := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/responses=%t", site.name, responses), func(t *testing.T) {
				setTestHome(t)
				type request struct{ transport, model, effort string }
				var mu sync.Mutex
				var requests []request
				var drop atomic.Bool
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body struct {
						Model           string `json:"model"`
						ReasoningEffort string `json:"reasoning_effort"`
						Reasoning       struct {
							Effort string `json:"effort"`
						} `json:"reasoning"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					transport := path.Base(r.URL.Path)
					mu.Lock()
					requests = append(requests, request{transport: transport, model: body.Model, effort: cmp.Or(body.ReasoningEffort, body.Reasoning.Effort)})
					mu.Unlock()
					if drop.CompareAndSwap(true, false) {
						connection, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						_ = connection.Close()
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					if transport == "responses" {
						fmt.Fprint(w, `data: {"type":"response.output_text.delta","output_index":0,"delta":"answer"}`+"\n\n")
						fmt.Fprint(w, `data: {"type":"response.completed","response":{"id":"resp_helper","status":"completed","usage":{"input_tokens":20,"output_tokens":3,"total_tokens":23}}}`+"\n\n")
						return
					}
					usageTestResponse(w, r)
				}))
				t.Cleanup(srv.Close)
				a := NewAgent(AgentConfig{
					Client:    parallelworks.NewClient(srv.URL, parallelworks.WithRetry(parallelworks.RetryConfig{MaxRetries: 3, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond, Multiplier: 2})),
					Model:     "me:test/model",
					SessionId: NewSessionId(), Workspace: t.TempDir(), Mode: permissions.ModeReadOnly, DisableTools: true,
				})
				t.Cleanup(func() { a.Close(t.Context()) })
				suppressAutoName(a)
				a.SetModelCatalog([]parallelworks.ModelEntry{{ID: "me:test/model", SupportsResponses: &responses, ReasoningEfforts: []string{"low", "high"}}})

				drop.Store(true)
				_ = site.run(t.Context(), a, nil)
				mu.Lock()
				attempts := len(requests)
				requests = nil
				mu.Unlock()

				progressed := false
				require.NoError(t, site.run(t.Context(), a, func() { progressed = true }))
				mu.Lock()
				last := requests[len(requests)-1]
				mu.Unlock()

				expected := want[site.name]
				expected.Transport = map[bool]string{false: "completions", true: "responses"}[responses]
				got := helperShape{
					Model: last.model, Effort: last.effort, Transport: last.transport, Attempts: attempts,
					Progressed: progressed, Purpose: lastUsagePurpose(t, a),
				}
				require.Equal(t, expected, got)
			})
		}
	}
}

func TestClaudeHelperRequestShapes(t *testing.T) {
	retried := strconv.Itoa(helperConnectionRetries)
	want := map[string]helperShape{
		"compaction":  {Model: "sonnet", ClaudeRetries: retried, Purpose: "compaction"},
		"naming":      {Model: "haiku", Effort: "low", ClaudeRetries: retried, Purpose: "naming"},
		"prompt hook": {Model: "sonnet", ClaudeRetries: "0", Progressed: true, Purpose: "hook"},
	}
	for _, site := range helperSites {
		t.Run(site.name, func(t *testing.T) {
			a, completions := claudeCompletionAgent(t)
			policies := filepath.Join(t.TempDir(), "policies.jsonl")
			t.Setenv("PW_CLAUDE_POLICY_LOG", policies)
			cache := a.claudeModels.forAccount("work")
			cache.mu.Lock()
			cache.models = []parallelworks.ModelEntry{
				{ID: "claude-code/sonnet", ReasoningEfforts: []string{"low", "high"}},
				{ID: "claude-code/haiku", ReasoningEfforts: []string{"low", "high"}},
			}
			cache.expires = time.Now().Add(time.Minute)
			cache.mu.Unlock()

			progressed := false
			require.NoError(t, site.run(t.Context(), a, func() { progressed = true }))

			var completion map[string]string
			lastJSONLine(t, completions, &completion)
			var policy struct {
				Env map[string]string `json:"env"`
			}
			lastJSONLine(t, policies, &policy)
			got := helperShape{
				Model: completion["model"], Effort: completion["effort"], ClaudeRetries: policy.Env["CLAUDE_CODE_MAX_RETRIES"],
				Progressed: progressed, Purpose: lastUsagePurpose(t, a),
			}
			require.Equal(t, want[site.name], got)
		})
	}
}
