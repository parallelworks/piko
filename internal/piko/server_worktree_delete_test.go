package piko

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
)

// worktreeSession starts a session in a new repository and moves it into a worktree EnterWorktree creates, with a
// file in it that removing the worktree would delete.
func worktreeSession(t *testing.T, s *appServer, mode string) (*liveSession, string, string) {
	t.Helper()
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: repo, Model: "o:p/m", PermissionMode: mode, RemoteControl: new(true)}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := ls.agent.enterWorktree(t.Context(), "delete-test", ""); err != nil || !strings.Contains(out, "Created worktree") {
		t.Fatalf("enter: %q, %v", out, err)
	}
	root := ls.agent.worktree.Load().Root
	testhome.WriteFile(t, filepath.Join(root, "work.txt"), "work")
	return ls, repo, root
}

func deleteSessionWith(t *testing.T, srvURL, id, choice, root, remoteUser string) (int, []byte) {
	t.Helper()
	query := url.Values{}
	if choice != "" {
		query.Set("worktree", choice)
		query.Set("worktreeRoot", root)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, srvURL+"/v1/sessions/"+id+"?"+query.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if remoteUser != "" {
		req.Header.Set("X-PW-User", remoteUser)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body
}

func requireKept(t *testing.T, id, root string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, "work.txt")); err != nil {
		t.Fatalf("the worktree's work is gone: %v", err)
	}
	if exists, err := sessionFileExists(id); err != nil || !exists {
		t.Fatalf("the session is gone: exists=%v err=%v", exists, err)
	}
}

func TestDeleteSessionKeepsItsWorktreeUnlessAsked(t *testing.T) {
	s, srv := newTestServer(t)
	ls, _, root := worktreeSession(t, s, "")
	id := ls.currentId()
	if status, body := deleteSessionWith(t, srv.URL, id, "", "", ""); status >= 300 {
		t.Fatalf("delete: status %d, body %s", status, body)
	}
	if exists, _ := sessionFileExists(id); exists {
		t.Fatal("the session was not deleted")
	}
	if _, err := os.Stat(filepath.Join(root, "work.txt")); err != nil {
		t.Fatalf("a plain delete removed the worktree: %v", err)
	}
}

func TestDeleteSessionRemovesItsWorktree(t *testing.T) {
	s, srv := newTestServer(t)
	ls, repo, root := worktreeSession(t, s, "")
	id := ls.currentId()
	state := getJSON[serverapi.SessionWorktree](t, srv.URL+"/v1/sessions/"+id+"/worktree")
	if state.Root != root || !state.Removable {
		t.Fatalf("worktree state = %+v", state)
	}
	if state.FileCount != 1 || len(state.Files) != 1 || state.Files[0] != "?? work.txt" || state.CommitCount != 0 || state.Unchecked {
		t.Fatalf("what removing it deletes = %+v", state)
	}
	if status, body := deleteSessionWith(t, srv.URL, id, "remove", root, ""); status >= 300 {
		t.Fatalf("delete: status %d, body %s", status, body)
	}
	if exists, _ := sessionFileExists(id); exists {
		t.Fatal("the session was not deleted")
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("the worktree is still there: %v", err)
	}
	if branches, _ := gitrepo.Output(t.Context(), repo, "branch", "--list", state.Branch); strings.TrimSpace(branches) != "" {
		t.Fatalf("the worktree's branch is still there: %q", branches)
	}
}

// An unloaded session answers from its header, so a session nobody has open can be deleted with its worktree.
func TestDeleteUnloadedSessionRemovesItsWorktree(t *testing.T) {
	s, srv := newTestServer(t)
	ls, _, root := worktreeSession(t, s, "")
	id := ls.currentId()
	s.drop(id, reasonIdle)
	if s.get(id) != nil {
		t.Fatal("the session is still hosted")
	}
	state := getJSON[serverapi.SessionWorktree](t, srv.URL+"/v1/sessions/"+id+"/worktree")
	if state.Root != root || !state.Removable || state.Instance != "" || !slices.Equal(state.Files, []string{"?? work.txt"}) {
		t.Fatalf("unloaded worktree state = %+v", state)
	}
	if status, body := deleteSessionWith(t, srv.URL, id, "remove", root, "remote-user"); status >= 300 {
		t.Fatalf("delete: status %d, body %s", status, body)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("the worktree is still there: %v", err)
	}
}

func TestUnloadedSessionWithoutItsWorktreeHasNone(t *testing.T) {
	s, srv := newTestServer(t)
	ls, repo, root := worktreeSession(t, s, "")
	id := ls.currentId()
	s.drop(id, reasonIdle)
	if out, err := gitrepo.Output(t.Context(), repo, "worktree", "remove", "--force", root); err != nil {
		t.Fatalf("remove the worktree by hand: %v %s", err, out)
	}
	if state := getJSON[serverapi.SessionWorktree](t, srv.URL+"/v1/sessions/"+id+"/worktree"); state.Root != "" || state.Removable {
		t.Fatalf("a gone worktree reads as %+v", state)
	}
	if status, body := deleteSessionWith(t, srv.URL, id, "remove", root, ""); status != http.StatusConflict || !strings.Contains(string(body), "worktree_changed") {
		t.Fatalf("remove a gone worktree: status %d, body %s", status, body)
	}
}

func TestDeleteWithWorktreeRefusesBeforeDeletingAnything(t *testing.T) {
	s, srv := newTestServer(t)
	ls, repo, root := worktreeSession(t, s, "")
	id := ls.currentId()

	if status, body := deleteSessionWith(t, srv.URL, id, "remove", root+"-other", ""); status != http.StatusConflict || !strings.Contains(string(body), "worktree_changed") {
		t.Fatalf("another root: status %d, body %s", status, body)
	}
	requireKept(t, id, root)

	ls.mu.Lock()
	ls.turnActive = true
	ls.mu.Unlock()
	status, body := deleteSessionWith(t, srv.URL, id, "remove", root, "")
	ls.mu.Lock()
	ls.turnActive = false
	ls.mu.Unlock()
	if status != http.StatusConflict || !strings.Contains(string(body), "session_busy") {
		t.Fatalf("mid-turn: status %d, body %s", status, body)
	}
	requireKept(t, id, root)

	other, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: repo, Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := other.agent.enterWorktree(t.Context(), "delete-test", ""); err != nil || !strings.Contains(out, "Reopened") {
		t.Fatalf("other session entering: %q, %v", out, err)
	}
	if status, body := deleteSessionWith(t, srv.URL, id, "remove", root, ""); status != http.StatusConflict || !strings.Contains(string(body), "worktree_in_use") {
		t.Fatalf("shared worktree: status %d, body %s", status, body)
	}
	requireKept(t, id, root)
}

// Removal runs once the session has stopped, so a worktree git leaves on disk keeps the session, and with it the record
// of where the worktree is.
func TestDeleteKeepsTheSessionWhenItsWorktreeStays(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a worktree from a read-only folder")
	}
	s, srv := newTestServer(t)
	ls, _, root := worktreeSession(t, s, "")
	id := ls.currentId()
	parent := filepath.Dir(root)
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	if status, body := deleteSessionWith(t, srv.URL, id, "remove", root, ""); status != http.StatusConflict || !strings.Contains(string(body), "worktree_remove_failed") {
		t.Fatalf("delete: status %d, body %s", status, body)
	}
	if !isDirectory(root) {
		t.Fatal("the worktree is gone, so the session had no reason to stay")
	}
	if exists, err := sessionFileExists(id); err != nil || !exists {
		t.Fatalf("the session went while its worktree stayed: exists=%v err=%v", exists, err)
	}
}

// Removing a worktree is an edit: a remote origin may not make it through a session it drives read-only.
func TestRemoteDeleteOfReadOnlySessionKeepsItsWorktree(t *testing.T) {
	s, srv := newTestServer(t)
	ls, _, root := worktreeSession(t, s, permissions.ModeReadOnly.String())
	id := ls.currentId()
	if status, body := deleteSessionWith(t, srv.URL, id, "remove", root, "remote-user"); status != http.StatusForbidden || !strings.Contains(string(body), "worktree_read_only") {
		t.Fatalf("remote remove: status %d, body %s", status, body)
	}
	requireKept(t, id, root)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/sessions/"+id+"/worktree/exit", strings.NewReader(`{"action":"remove","discard":true}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-PW-User", "remote-user")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("remote exit with remove: status %d", resp.StatusCode)
	}
	requireKept(t, id, root)
}
