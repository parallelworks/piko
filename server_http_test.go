package code

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// The web relays Stop with no body; a 404 for the unknown session proves the
// handler ran rather than huma refusing the request before it.
func TestInterruptAcceptsAnEmptyBody(t *testing.T) {
	setTestHome(t)
	_, api := humatest.New(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	s.registerRoutes(api)

	resp := api.Post("/v1/sessions/20260924-120000-aaaa/interrupt")
	if resp.Code != http.StatusNotFound || !strings.Contains(resp.Body.String(), "session is not live") {
		t.Fatalf("interrupt with no body = %d %s, want 404 session is not live", resp.Code, resp.Body.String())
	}

	resp = api.Post("/v1/sessions/20260924-120000-aaaa/interrupt", map[string]any{"turnId": "t1"})
	if resp.Code != http.StatusNotFound {
		t.Fatalf("interrupt with a turn id = %d %s, want 404", resp.Code, resp.Body.String())
	}
}

// Watchers other than the one that pressed Stop see only the turn's closing
// error, so it must say it was an interrupt rather than read as a failure.
func TestInterruptedTurnEndsWithAFlaggedError(t *testing.T) {
	s, srv := newTestServer(t)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	events, _, unwatch := ls.watch(0)
	defer unwatch()

	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/messages", serverapi.MessageRequest{Text: "hello"}); status >= 300 {
		t.Fatalf("message: %d %s", status, body)
	}
	var seen []string
	next := func() serverapi.StreamEvent {
		t.Helper()
		select {
		case ev := <-events:
			seen = append(seen, ev.Type)
			return ev
		case <-time.After(10 * time.Second):
			t.Fatalf("no event within 10s; saw %v", seen)
			return serverapi.StreamEvent{}
		}
	}
	// An event from the agent itself means the turn got past expansion; an
	// interrupt before that ends the turn with "done" and no error at all.
	for ev := next(); ev.Type == serverapi.EventUserMessage || ev.Type == "state"; ev = next() {
	}

	if status, body := do(t, http.MethodPost, srv.URL+"/v1/sessions/"+id+"/interrupt", nil); status != http.StatusNoContent {
		t.Fatalf("interrupt: %d %s", status, body)
	}
	for {
		ev := next()
		if ev.Type == "done" {
			t.Fatalf("an interrupted turn ended with done; saw %v", seen)
		}
		if ev.Type == "error" {
			if !ev.Interrupted {
				t.Fatalf("closing error %q is not flagged as interrupted", ev.Content)
			}
			break
		}
	}
	waitTurnFlagCleared(t, ls)
}
