package piko

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
)

func TestGuardedWorktreeExit(t *testing.T) {
	s, srv := newTestServer(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: repo, Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := ls.agent.enterWorktree(t.Context(), "exit-test", ""); err != nil || !strings.Contains(out, "Created worktree") {
		t.Fatalf("enter: %q, %v", out, err)
	}
	root := ls.agent.worktree.Load().Root
	testhome.WriteFile(t, filepath.Join(root, "keep.txt"), "work")
	url := srv.URL + "/v1/sessions/" + ls.currentId() + "/worktree/exit"
	req := serverapi.ExitWorktreeRequest{Action: "remove", Discard: true, ExpectedRoot: root, ExpectedInstance: ls.agent.WorktreeState(t.Context(), false).Instance}

	for _, tc := range []struct {
		name string
		set  func(bool)
	}{
		{"turn", func(on bool) { ls.turnActive = on }},
		{"goal", func(on bool) { ls.goalPending = on }},
		{"quiet window", func(on bool) { ls.forking = on }},
		{"child turn", func(on bool) {
			if on {
				ls.childTurns["child"] = true
			} else {
				delete(ls.childTurns, "child")
			}
		}},
		{"local shell", func(on bool) {
			if on {
				ls.localShells = 1
			} else {
				ls.localShells = 0
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls.mu.Lock()
			tc.set(true)
			ls.mu.Unlock()
			status, body := postJSON(t, url, req)
			ls.mu.Lock()
			tc.set(false)
			ls.mu.Unlock()
			if status != http.StatusConflict {
				t.Fatalf("status %d, body %s", status, body)
			}
			if _, err := os.Stat(filepath.Join(root, "keep.txt")); err != nil {
				t.Fatalf("work was removed: %v", err)
			}
		})
	}
	wrong := req
	wrong.ExpectedRoot = root + "-other"
	if status, body := postJSON(t, url, wrong); status != http.StatusOK || !strings.Contains(string(body), "not removed") {
		t.Fatalf("wrong root: status %d, body %s", status, body)
	}
	if _, err := os.Stat(filepath.Join(root, "keep.txt")); err != nil {
		t.Fatalf("wrong root removed work: %v", err)
	}
	missing := req
	missing.ExpectedInstance = ""
	if status, body := postJSON(t, url, missing); status != http.StatusOK || !strings.Contains(string(body), "not removed") {
		t.Fatalf("missing instance: status %d, body %s", status, body)
	}
	if _, err := ls.agent.exitWorktree(t.Context(), "keep", false); err != nil {
		t.Fatal(err)
	}
	if out, err := ls.agent.enterWorktree(t.Context(), "exit-test", ""); err != nil || !strings.Contains(out, "Reopened") {
		t.Fatalf("reopen: %q, %v", out, err)
	}
	reopened := ls.agent.WorktreeState(t.Context(), false)
	if reopened.Root != root || reopened.Instance == "" || reopened.Instance == req.ExpectedInstance {
		t.Fatalf("reopened worktree identity: %+v", reopened)
	}
	if status, body := postJSON(t, url, req); status != http.StatusOK || !strings.Contains(string(body), "not removed") {
		t.Fatalf("stale instance: status %d, body %s", status, body)
	}
	if _, err := os.Stat(filepath.Join(root, "keep.txt")); err != nil {
		t.Fatalf("stale instance removed work: %v", err)
	}
	req.ExpectedInstance = reopened.Instance
	automatic := req
	automatic.Discard = false
	if status, body := postJSON(t, url, automatic); status != http.StatusOK || !strings.Contains(string(body), "not removed") {
		t.Fatalf("automatic removal: status %d, body %s", status, body)
	}
	other, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: repo, Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := other.agent.enterWorktree(t.Context(), "exit-test", ""); err != nil || !strings.Contains(out, "Reopened") {
		t.Fatalf("other session entering: %q, %v", out, err)
	}
	if status, body := postJSON(t, url, req); status != http.StatusOK || !strings.Contains(string(body), "another live session") {
		t.Fatalf("remove shared worktree: status %d, body %s", status, body)
	}
	if _, err := other.agent.exitWorktree(t.Context(), "keep", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: root, Model: "o:p/m"}, false, false); err != nil {
		t.Fatal(err)
	}
	if status, body := postJSON(t, url, req); status != http.StatusOK || !strings.Contains(string(body), "another live session") {
		t.Fatalf("remove workspace of another session: status %d, body %s", status, body)
	}
	if _, err := os.Stat(filepath.Join(root, "keep.txt")); err != nil {
		t.Fatalf("worktree was removed: %v", err)
	}
}

func TestWorktreeExitUsesRequestOrigin(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode("bypass-permissions"))
	ls, repo, root := worktreeSession(t, s, "bypass-permissions")
	path := "/v1/sessions/" + ls.currentId() + "/worktree/exit"
	testhome.Git(t, repo, "config", "extensions.worktreeConfig", "true")
	testhome.Git(t, root, "config", "--worktree", "include.path", "absent-entered.conf")
	req := serverapi.ExitWorktreeRequest{Action: "remove"}
	refused := func(reason string) {
		t.Helper()
		out := exitWorktreeOutcome(t, remote.URL+path, req)
		if out.Outcome != serverapi.WorktreeRefused || !strings.Contains(out.Message, reason) || ls.agent.WorktreeDir() != root {
			t.Fatalf("remote exit = %+v; want refusal for %s without leaving %s", out, reason, root)
		}
		if ls.agent.engine.RemoteTurn() {
			t.Fatal("remote exit changed the origin of the turn")
		}
	}
	refused("absent-entered.conf")
	testhome.Git(t, repo, "config", "--worktree", "include.path", "absent-workspace.conf")
	req.Discard = true
	refused("absent-workspace.conf")
	req.ExpectedRoot, req.ExpectedInstance = root, ls.agent.worktree.Load().instance
	refused("absent-workspace.conf")
	ls.agent.engine.SetRemoteTurn(true)
	req.ExpectedRoot, req.ExpectedInstance = "", ""
	if out := exitWorktreeOutcome(t, local.URL+path, req); out.Outcome != serverapi.WorktreeRemoved || !ls.agent.engine.RemoteTurn() {
		t.Fatalf("local bypass exit = %+v; want removal without changing the turn origin", out)
	}
}

func TestGuardedWorktreeExitClaimsTurnSlot(t *testing.T) {
	s, srv := newTestServer(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: repo, Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ls.agent.enterWorktree(t.Context(), "exit-test", ""); err != nil {
		t.Fatal(err)
	}
	root := ls.agent.worktree.Load().Root
	ls.agent.worktreeMu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := ls.exitIdleWorktree(t.Context(), ls.currentId(), serverapi.ExitWorktreeRequest{Action: "remove", Discard: true, ExpectedRoot: root, ExpectedInstance: ls.agent.WorktreeState(t.Context(), false).Instance}, false)
		done <- err
	}()
	if !testwait.ReachedWithin(t, 5*time.Second, "exit to claim the session", func() bool {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		return ls.worktreeExit
	}) {
		ls.agent.worktreeMu.Unlock()
		return
	}
	queued, err := ls.submit(turnPrompt{text: "later", turnId: "later"})
	if queued || !errors.Is(err, ErrTurnBusy) {
		t.Errorf("submit during exit: queued=%v err=%v", queued, err)
	}
	if ls.withdrawQueued("later") {
		t.Error("rejected turn was queued")
	}
	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.currentId()+"/messages", serverapi.MessageRequest{Text: "later over HTTP"}); status != http.StatusConflict {
		t.Errorf("HTTP submit during exit: status %d, body %s", status, body)
	}
	ls.agent.worktreeMu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
