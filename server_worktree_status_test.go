package code

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestWorktreeStatusUsesRequestOrigin(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	ls, repo, root := worktreeSession(t, s, permissions.ModeBypass.String())
	id := ls.currentId()
	path := "/v1/sessions/" + id + "/worktree"
	assertStatus := func(url string, refused bool) {
		t.Helper()
		state := getJSON[serverapi.SessionWorktree](t, url+path)
		if state.Root != root || state.Unchecked != refused {
			t.Fatalf("worktree status: %+v, want root %s and unchecked=%t", state, root, refused)
		}
		if refused {
			if state.FileCount != 0 || !strings.Contains(state.Changes, workspaceRepositoryChangedReason) {
				t.Fatalf("status was not withheld for the repository change: %+v", state)
			}
		} else if !strings.Contains(state.Changes, "work.txt") {
			t.Fatalf("status should list the worktree's file: %+v", state)
		}
	}
	assertStatus(remote.URL, false)
	// An absent include changes what the baseline records without naming an executable.
	appendConfig(t, filepath.Join(repo, ".git", "config"), "[include]\n\tpath = absent.conf\n")
	assertStatus(remote.URL, true)
	if ls.agent.engine.RemoteTurn() {
		t.Fatal("remote status changed the origin of the turn")
	}
	ls.agent.engine.SetRemoteTurn(true)
	assertStatus(local.URL, false)
	if !ls.agent.engine.RemoteTurn() {
		t.Fatal("local status changed the origin of the turn")
	}

	s.drop(id, reasonIdle)
	assertStatus(remote.URL, true)
	assertStatus(local.URL, false)
	if s.get(id) != nil {
		t.Fatal("status loaded the saved session")
	}
}

func TestSavedWorktreeStatusWithoutABaseline(t *testing.T) {
	setTestHome(t)
	s := &Session{Id: NewSessionId(), Workspace: t.TempDir()}
	if err := SaveSession(s); err != nil {
		t.Fatal(err)
	}
	if reason := savedRepositoryChange(s.Id, true)(s.Workspace); reason == "" {
		t.Error("remote status trusted the workspace without a recorded baseline")
	}
	if reason := savedRepositoryChange(s.Id, false)(s.Workspace); reason != "" {
		t.Errorf("local legacy status was refused: %s", reason)
	}
}
