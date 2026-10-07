package code

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// A message waiting behind the running turn can be taken back until its own
// turn starts; the rest of the queue keeps its order.
func TestWithdrawQueuedMessage(t *testing.T) {
	s, srv := newTestServer(t)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	send := func(text string) serverapi.MessageResponse {
		t.Helper()
		status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/messages", serverapi.MessageRequest{Text: text})
		if status >= 300 {
			t.Fatalf("message %q: %d %s", text, status, body)
		}
		var out serverapi.MessageResponse
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	send("first")
	second, third := send("second"), send("third")
	if !second.Queued || !third.Queued {
		t.Fatalf("messages behind a running turn should queue: %+v %+v", second, third)
	}

	withdraw := func(turnId string) int {
		t.Helper()
		status, _ := do(t, http.MethodDelete, srv.URL+"/v1/sessions/"+id+"/queued/"+turnId, nil)
		return status
	}
	if got := withdraw(second.TurnId); got != http.StatusNoContent {
		t.Fatalf("withdraw queued = %d, want 204", got)
	}
	if got := withdraw(second.TurnId); got != http.StatusConflict {
		t.Fatalf("withdraw twice = %d, want 409", got)
	}
	ls.mu.Lock()
	left := make([]string, 0, len(ls.queued))
	for _, p := range ls.queued {
		left = append(left, p.text)
	}
	ls.mu.Unlock()
	if len(left) != 1 || left[0] != "third" {
		t.Fatalf("queue after withdrawing = %v, want [third]", left)
	}
	ls.interrupt()
	waitTurnFlagCleared(t, ls)
}
