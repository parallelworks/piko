package piko

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func stallTestAgents(t *testing.T, budget time.Duration, handler http.HandlerFunc) (*Agent, *Agent) {
	t.Helper()
	setTestHome(t)
	srv := httptest.NewTestServer(t, handler)
	httpClient := srv.Client()
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass})
	child := NewAgent(AgentConfig{
		Client:       parallelworks.NewClient(srv.URL, parallelworks.WithHTTPClient(httpClient)),
		Model:        "glm-4.6",
		Workspace:    root.workspace,
		Mode:         permissions.ModeBypass,
		StallTimeout: budget,
	})
	child.modelMetadataLoaded = true
	return root, child
}

func TestRunChildTurnCutsOffStalledChild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 50 * time.Millisecond
		root, child := stallTestAgents(t, budget, func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(2 * time.Second) //nolint:forbidigo // fake time keeps the response beyond the stall budget
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"too late\"}}]}\n\ndata: [DONE]\n\n")
		})

		start := time.Now()
		content, err := runChildTurn(root, child, t.Context(), SubagentRequest{
			ID: "task-1", Description: "stalled", Prompt: "wait", Background: true,
		}, taskFromMainMarker, nil)
		if !errors.Is(err, errSubagentStalled) || content != "" {
			t.Fatalf("stalled child content = %q, err = %v; want stall without content", content, err)
		}
		if elapsed := time.Since(start); elapsed != budget {
			t.Fatalf("stalled child elapsed = %v, want %v", elapsed, budget)
		}
	})
}

const (
	progressStallBudget = time.Second
	progressEventPace   = 400 * time.Millisecond
)

func TestRunChildTurnCountsUnrenderedStreamEventsAsProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, child := stallTestAgents(t, progressStallBudget, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for range 5 {
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"\"},\"finish_reason\":null,\"index\":0}]}\n\n")
				w.(http.Flusher).Flush()
				time.Sleep(progressEventPace) //nolint:forbidigo // fake time separates progress events across the stall budget
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"report\"}}]}\n\ndata: [DONE]\n\n")
		})

		start := time.Now()
		content, err := runChildTurn(root, child, t.Context(), SubagentRequest{
			ID: "task-1", Description: "thinking", Prompt: "work", Background: true,
		}, taskFromMainMarker, nil)
		if err != nil || content != "report" {
			t.Fatalf("silently streaming child content = %q, err = %v; want report without error", content, err)
		}
		if elapsed := time.Since(start); elapsed != 5*progressEventPace {
			t.Fatalf("stream elapsed = %v, want %v", elapsed, 5*progressEventPace)
		}
	})
}

func TestRunChildTurnKeepsWorkingChildPastTheStallBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		root, child := stallTestAgents(t, progressStallBudget, func(w http.ResponseWriter, _ *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if n < 4 {
				fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"read-%d","function":{"name":"ReadFile","arguments":"{\"path\":\"input.txt\"}"}}]},"finish_reason":null}]}`+"\n\n", n)
				w.(http.Flusher).Flush()
				time.Sleep(progressEventPace) //nolint:forbidigo // fake time makes the complete tool loop outlive the stall budget
				fmt.Fprint(w, "data: [DONE]\n\n")
				return
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"report\"}}]}\n\ndata: [DONE]\n\n")
		})
		if err := os.WriteFile(filepath.Join(child.workspace, "input.txt"), []byte("read fixture"), 0o600); err != nil {
			t.Fatal(err)
		}

		start := time.Now()
		content, err := runChildTurn(root, child, t.Context(), SubagentRequest{
			ID: "task-1", Description: "long", Prompt: "work", Background: true,
		}, taskFromMainMarker, nil)
		if err != nil || content != "report" {
			t.Fatalf("working child content = %q, err = %v; want report without error", content, err)
		}
		if calls.Load() != 4 {
			t.Fatalf("requests = %d, want 4", calls.Load())
		}
		if elapsed := time.Since(start); elapsed != 3*progressEventPace || elapsed <= progressStallBudget {
			t.Fatalf("tool loop elapsed = %v, want %v beyond the stall budget", elapsed, 3*progressEventPace)
		}
		results := 0
		for _, msg := range child.messages {
			if msg.Role == "tool" {
				results++
				if !strings.Contains(chatcontent.Text(msg.Content), "read fixture") {
					t.Errorf("tool result = %v, want fixture content", msg.Content)
				}
			}
		}
		if results != 3 {
			t.Fatalf("tool results = %d, want 3", results)
		}
	})
}
