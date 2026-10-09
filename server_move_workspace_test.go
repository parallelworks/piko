package code

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func attachBody(workspace string, move bool) map[string]any {
	return map[string]any{"workspace": workspace, "moveWorkspace": move}
}

// seedSessionIn saves a session opened to remote drive, so only the move itself can refuse a remote caller.
func seedSessionIn(t *testing.T, id, workspace string) {
	t.Helper()
	if err := SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: workspace, RemoteControl: true, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := appendMessage(id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, false); err != nil {
		t.Fatal(err)
	}
}

func TestAttachMovesASessionWhoseWorkspaceIsGone(t *testing.T) {
	s, srv := newTestServer(t)
	gone := filepath.Join(t.TempDir(), "work")
	here, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := "20240101-000000-4444"
	seedSessionIn(t, id, gone)
	url := srv.URL + "/v1/sessions/" + id + "/attach"

	status, body := postJSON(t, url, attachBody(here, false))
	if status != http.StatusUnprocessableEntity || !strings.Contains(string(body), "no longer exists") {
		t.Fatalf("attach without moving: %d %s, want 422 naming the missing workspace", status, body)
	}

	data, err := json.Marshal(attachBody(here, true))
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-PW-User", "remote-user")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	refusal, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(refusal), "host_only") {
		t.Fatalf("remote move: %d %s, want 403 host_only", resp.StatusCode, refusal)
	}
	if s.get(id) != nil {
		t.Fatal("a refused remote move must not adopt the session")
	}

	if status, body := postJSON(t, url, attachBody(here, true)); status != http.StatusOK {
		t.Fatalf("attach moving here: %d %s", status, body)
	}
	if got := s.get(id).agent.workspace; got != here {
		t.Fatalf("session runs in %q, want %q", got, here)
	}
	saved, _, _, err := LoadSession(id)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Workspace != here {
		t.Fatalf("header records %q, want the moved-to %q", saved.Workspace, here)
	}
}

func TestAttachMoveRefusesALiveSessionInAnotherWorkspace(t *testing.T) {
	s, srv := newTestServer(t)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/attach", attachBody(t.TempDir(), true))
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("moving a live session: %d %s, want 422", status, body)
	}
}
