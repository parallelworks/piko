package code

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func exitWorktreeOutcome(t *testing.T, url string, req serverapi.ExitWorktreeRequest) serverapi.ExitWorktreeResponse {
	t.Helper()
	status, body := postJSON(t, url, req)
	if status != http.StatusOK {
		t.Fatalf("exit: status %d, body %s", status, body)
	}
	var out serverapi.ExitWorktreeResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWorktreeExitReportsItsOutcome(t *testing.T) {
	s, srv := newTestServer(t)
	ls, repo, root := worktreeSession(t, s, "")
	url := srv.URL + "/v1/sessions/" + ls.currentId() + "/worktree/exit"
	guarded := func(action string) serverapi.ExitWorktreeRequest {
		return serverapi.ExitWorktreeRequest{Action: action, Discard: true, ExpectedRoot: root, ExpectedInstance: ls.agent.WorktreeState(t.Context(), false).Instance}
	}

	stale := guarded("keep")
	stale.ExpectedRoot = root + "-other"
	if out := exitWorktreeOutcome(t, url, stale); out.Outcome != serverapi.WorktreeChanged || ls.agent.WorktreeDir() == "" {
		t.Fatalf("another root: %+v, works in %q", out, ls.agent.WorktreeDir())
	}

	other, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: root, Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if out := exitWorktreeOutcome(t, url, guarded("remove")); out.Outcome != serverapi.WorktreeInUse {
		t.Fatalf("remove a worktree another session works in: %+v", out)
	}
	s.drop(other.currentId(), reasonOther)

	if out := exitWorktreeOutcome(t, url, guarded("keep")); out.Outcome != serverapi.WorktreeLeft || ls.agent.WorktreeDir() != "" {
		t.Fatalf("keep: %+v, works in %q", out, ls.agent.WorktreeDir())
	}
	if _, err := os.Stat(filepath.Join(root, "work.txt")); err != nil {
		t.Fatalf("keeping the worktree removed its work: %v", err)
	}
	if out := exitWorktreeOutcome(t, url, guarded("keep")); out.Outcome != serverapi.WorktreeChanged {
		t.Fatalf("leave with no worktree: %+v", out)
	}

	if _, err := ls.agent.enterWorktree(t.Context(), "delete-test", ""); err != nil {
		t.Fatal(err)
	}
	if out := exitWorktreeOutcome(t, url, guarded("remove")); out.Outcome != serverapi.WorktreeRemoved {
		t.Fatalf("remove: %+v", out)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("the worktree is still there: %v", err)
	}

	byPath := filepath.Join(repo, ".agents", "worktrees", "by-path")
	if out, err := exec.CommandContext(t.Context(), "git", "-C", repo, "worktree", "add", "-q", "-b", "by-path", byPath).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v %s", err, out)
	}
	if _, err := ls.agent.enterWorktree(t.Context(), "", byPath); err != nil {
		t.Fatal(err)
	}
	enteredByPath := serverapi.ExitWorktreeRequest{Action: "keep", ExpectedRoot: ls.agent.WorktreeState(t.Context(), false).Root, ExpectedInstance: ls.agent.WorktreeState(t.Context(), false).Instance}
	if out := exitWorktreeOutcome(t, url, enteredByPath); out.Outcome != serverapi.WorktreeLeft || ls.agent.WorktreeDir() != "" {
		t.Fatalf("a guarded keep of a worktree entered by path: %+v, works in %q", out, ls.agent.WorktreeDir())
	}
	if !isDirectory(byPath) {
		t.Fatal("keeping a worktree entered by path removed it")
	}
}
