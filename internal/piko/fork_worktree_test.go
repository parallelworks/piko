package piko

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
)

func forkSessionThrough(t *testing.T, srvURL, id, remoteUser string) serverapi.ForkResponse {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srvURL+"/v1/sessions/"+id+"/fork", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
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
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fork: status %d, body %s", resp.StatusCode, body)
	}
	var out serverapi.ForkResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func forkedWorktree(t *testing.T, id string) *SessionWorktree {
	t.Helper()
	header, _, _, err := LoadSession(id)
	if err != nil {
		t.Fatal(err)
	}
	return header.Worktree
}

// A copy works in a worktree of its own: the session's committed work comes with it, its
// uncommitted changes stay where they are, and each session can remove only its own worktree.
func TestForkWorksInAWorktreeOfItsOwn(t *testing.T) {
	s, srv := newTestServer(t)
	ls, repo, root := worktreeSession(t, s, "")
	testhome.WriteFile(t, filepath.Join(root, "committed.txt"), "done")
	testhome.Git(t, root, "add", "committed.txt")
	testhome.Git(t, root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "work")
	head := testhome.Git(t, root, "rev-parse", "HEAD")
	parent := ls.currentId()
	for task, rec := range map[string]*SessionWorktree{
		"here":      {Root: root, Dir: root},
		"elsewhere": {Root: "/elsewhere/wt", Dir: "/elsewhere/wt"},
	} {
		if err := SaveSession(&Session{Id: SubagentSessionId(parent, task), Workspace: repo, Model: "o:p/m", Worktree: rec}); err != nil {
			t.Fatal(err)
		}
	}

	forked := forkSessionThrough(t, srv.URL, parent, "")
	wt := forkedWorktree(t, forked.Id)
	if wt == nil || !strings.HasPrefix(wt.Name, "fork-") || wt.Branch != worktreeBranchPrefix+wt.Name ||
		wt.Root != filepath.Join(repo, ".agents", "worktrees", wt.Name) || wt.Dir != wt.Root || wt.Hook || testhome.Git(t, wt.Root, "rev-parse", "HEAD") != head {
		t.Fatalf("the copy's worktree = %+v, want a new one at %s", wt, head)
	}
	want := "⑂ Forked this conversation into a new session in its own worktree at " + wt.Root + ", on branch " + wt.Branch +
		". Your uncommitted changes stay in this checkout: the worktree starts at its last commit."
	if forked.Output != want {
		t.Fatalf("output = %q, want %q", forked.Output, want)
	}
	if _, err := os.Stat(filepath.Join(wt.Root, "committed.txt")); err != nil {
		t.Errorf("the session's committed work isn't in the copy's worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt.Root, "work.txt")); !os.IsNotExist(err) {
		t.Errorf("the session's uncommitted work is in the copy's worktree: %v", err)
	}

	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+forked.Id+"/attach", map[string]any{}); status != http.StatusOK {
		t.Fatalf("attach the copy: status %d, body %s", status, body)
	}
	copied := s.get(forked.Id)
	if copied == nil {
		t.Fatal("the copy is not hosted after attaching")
	}
	if dir := copied.agent.WorktreeDir(); dir != wt.Dir {
		t.Fatalf("the copy works in %q, want its own worktree %q", dir, wt.Dir)
	}
	if state := copied.agent.WorktreeState(t.Context(), false); !state.Removable {
		t.Errorf("the copy can't remove its own worktree: %+v", state)
	}
	if state := ls.agent.WorktreeState(t.Context(), false); state.Root != root || !state.Removable {
		t.Errorf("the session's worktree = %+v, want %s and removable", state, root)
	}

	for task, want := range map[string]*SessionWorktree{"here": nil, "elsewhere": {Root: "/elsewhere/wt", Dir: "/elsewhere/wt"}} {
		got := forkedWorktree(t, SubagentSessionId(forked.Id, task))
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("copied subagent %s works in %+v, want %+v", task, got, want)
		}
	}
}

// The copy works in the directory of its worktree that the session works in, and a clean checkout leaves nothing out.
func TestForkWorksInTheSessionsDirectoryOfItsWorktree(t *testing.T) {
	s, srv := newTestServer(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	testhome.WriteFile(t, filepath.Join(repo, "pkg", "main.go"), "package main")
	testhome.Git(t, repo, "add", "pkg")
	testhome.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "pkg")
	ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: filepath.Join(repo, "pkg"), Model: "o:p/m"}, false, false)
	if err != nil {
		t.Fatal(err)
	}

	forked := forkSessionThrough(t, srv.URL, ls.currentId(), "")
	wt := forkedWorktree(t, forked.Id)
	if wt == nil || wt.Dir != filepath.Join(wt.Root, "pkg") {
		t.Fatalf("the copy's worktree = %+v, want it to work in its pkg", wt)
	}
	if strings.Contains(forked.Output, "uncommitted") {
		t.Errorf("a clean checkout's fork mentions uncommitted changes: %q", forked.Output)
	}
	// The repository doesn't ignore .agents/, so the first copy's worktree shows in its status.
	if again := forkSessionThrough(t, srv.URL, ls.currentId(), ""); strings.Contains(again.Output, "uncommitted") {
		t.Errorf("a fork after another mentions uncommitted changes: %q", again.Output)
	}
}

// The copy shares the session's checkout where it can't have a worktree of its own, and says why.
func TestForkSharesTheCheckoutWhereItCantHaveAWorktree(t *testing.T) {
	t.Run("outside git", func(t *testing.T) {
		s, srv := newTestServer(t)
		ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
		if err != nil {
			t.Fatal(err)
		}
		forked := forkSessionThrough(t, srv.URL, ls.currentId(), "")
		if want := "⑂ Forked this conversation into a new session in this same checkout, since it isn't in a git repository."; forked.Output != want {
			t.Errorf("output = %q, want %q", forked.Output, want)
		}
		if wt := forkedWorktree(t, forked.Id); wt != nil {
			t.Errorf("the copy's worktree = %+v, want none", wt)
		}
	})

	for _, tc := range []struct {
		name, mode, remoteUser, reason string
		hook                           bool
	}{
		{name: "a WorktreeCreate hook", hook: true, reason: "this repository makes its worktrees with a WorktreeCreate hook, and /fork does not run that hook"},
		{name: "remote read-only", mode: "read-only", remoteUser: "remote-user", reason: "the session can't change files when driven remotely"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, srv := newTestServer(t)
			ls, _, root := worktreeSession(t, s, tc.mode)
			if tc.hook {
				attachUserHooks(t, ls.agent, map[hooks.Event]string{hooks.WorktreeCreate: "exit 1"})
			}
			forked := forkSessionThrough(t, srv.URL, ls.currentId(), tc.remoteUser)
			if want := "⑂ Forked this conversation into a new session in this same checkout, since " + tc.reason + "."; forked.Output != want {
				t.Errorf("output = %q, want %q", forked.Output, want)
			}
			if wt := forkedWorktree(t, forked.Id); wt == nil || *wt != (SessionWorktree{Root: root, Dir: root}) {
				t.Errorf("the copy's worktree = %+v, want the session's %s, which it can't remove", wt, root)
			}
		})
	}

	t.Run("a read-only session forked where it runs", func(t *testing.T) {
		s, srv := newTestServer(t)
		ls, _, root := worktreeSession(t, s, "read-only")
		forked := forkSessionThrough(t, srv.URL, ls.currentId(), "")
		if wt := forkedWorktree(t, forked.Id); wt == nil || wt.Root == root || wt.Name == "" {
			t.Errorf("the copy's worktree = %+v, want one of its own", wt)
		}
	})
}

func TestPlaceForkWithoutARecordedBaseline(t *testing.T) {
	setTestHome(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	copied := &Session{Id: NewSessionId(), Workspace: repo, PermissionMode: "accept-edits"}
	place, err := placeFork(t.Context(), copied, true)
	if err != nil || place.worktree != nil || !strings.Contains(place.shared, "no record") {
		t.Fatalf("remote fork = %+v, %v; want a shared checkout without a baseline", place, err)
	}
	place, err = placeFork(t.Context(), copied, false)
	if err != nil || place.worktree == nil {
		t.Errorf("local legacy fork = %+v, %v; want a new worktree", place, err)
	}
}

func TestPlaceForkChecksBothCheckouts(t *testing.T) {
	for _, changed := range []string{"workspace", "entered"} {
		t.Run(changed, func(t *testing.T) {
			setTestHome(t)
			repo := fspath.Canonicalize(t.TempDir())
			entered := filepath.Join(repo, ".agents", "worktrees", "entered")
			testhome.InitGit(t, repo)
			testhome.Git(t, repo, "config", "extensions.worktreeConfig", "true")
			testhome.Git(t, repo, "worktree", "add", "--detach", entered, "HEAD")
			_, programs := (&gitguard.Baseline{}).Check(repo)
			copied := &Session{
				Id: NewSessionId(), Workspace: repo, PermissionMode: "accept-edits", Worktree: &SessionWorktree{Root: entered, Dir: entered},
				repositoryBaseline: &SessionRepositoryBaseline{Programs: programs},
			}
			dir := repo
			if changed == "entered" {
				dir = entered
			}
			testhome.Git(t, dir, "config", "--worktree", "include.path", "absent.conf")
			place, err := placeFork(t.Context(), copied, true)
			if err != nil || place.worktree != nil || !strings.Contains(place.shared, "absent.conf") || copied.Worktree.Dir != entered {
				t.Errorf("fork with a change in %s = %+v, %v; want to keep sharing %s", changed, place, err, entered)
			}
		})
	}
}

// A copied subagent that worked in a worktree goes on working there, and that worktree stays the original's to remove.
func TestForkedSubagentBorrowsItsWorktree(t *testing.T) {
	setTestHome(t)
	parent := NewSessionId()
	if err := SaveSession(&Session{Id: parent, Workspace: "/src/core", Model: "o:p/m"}); err != nil {
		t.Fatal(err)
	}
	rec := SessionWorktree{Root: "/src/core/.agents/worktrees/fix", Dir: "/src/core/.agents/worktrees/fix", Name: "fix", Branch: "worktree-fix"}
	if err := SaveSession(&Session{Id: SubagentSessionId(parent, "task-1"), Workspace: "/src/core", Model: "o:p/m", Worktree: &rec}); err != nil {
		t.Fatal(err)
	}
	fork, err := forkSavedSession(parent, "")
	if err != nil {
		t.Fatal(err)
	}
	child, _, _, err := LoadSession(SubagentSessionId(fork.Id, "task-1"))
	if err != nil {
		t.Fatal(err)
	}
	if want := (SessionWorktree{Root: rec.Root, Dir: rec.Dir}); child.Worktree == nil || *child.Worktree != want {
		t.Fatalf("the copied subagent's worktree = %+v, want %+v", child.Worktree, want)
	}
	original, _, _, err := LoadSession(SubagentSessionId(parent, "task-1"))
	if err != nil {
		t.Fatal(err)
	}
	if original.Worktree == nil || *original.Worktree != rec {
		t.Fatalf("forking changed the original subagent's worktree: %+v", original.Worktree)
	}
}

// An unused session the idle sweep deletes would take the only record of a worktree made for it.
func TestASessionWithAWorktreeIsNeverUntouched(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	if err := SaveSession(&Session{Id: id, Workspace: "/src/core", Model: "o:p/m"}); err != nil {
		t.Fatal(err)
	}
	if !untouchedSession(id) {
		t.Fatal("a session nobody used is not untouched")
	}
	if err := SaveSession(&Session{Id: id, Workspace: "/src/core", Model: "o:p/m", Worktree: &SessionWorktree{Root: "/src/core/.agents/worktrees/fork-a1b2c3", Dir: "/src/core/.agents/worktrees/fork-a1b2c3", Name: "fork-a1b2c3"}}); err != nil {
		t.Fatal(err)
	}
	if untouchedSession(id) {
		t.Fatal("a session with a worktree is untouched")
	}

	worktrees, err := statedirs.SessionWorktrees()
	if err != nil {
		t.Fatal(err)
	}
	legacy := NewSessionId()
	if err := SaveSession(&Session{Id: legacy, Workspace: filepath.Join(worktrees, "a1b2c3d4", "core"), Model: "o:p/m"}); err != nil {
		t.Fatal(err)
	}
	if untouchedSession(legacy) {
		t.Fatal("a session in a checkout an earlier release's w made is untouched")
	}
}
