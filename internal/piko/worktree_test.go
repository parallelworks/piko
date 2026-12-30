package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func worktreeTestAgent(t *testing.T, mode permissions.Mode, confirm approval.ConfirmFunc) (*Agent, string) {
	t.Helper()
	setTestHome(t)
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	testhome.Git(t, repo, "branch", "-M", "main")
	a := NewAgent(AgentConfig{Workspace: repo, SessionId: "wt-session", Mode: mode, ConfirmDangerous: confirm})
	return a, repo
}

// saveUserHooks writes command hooks to the user's settings, which a session loads as it opens.
func saveUserHooks(t *testing.T, commands map[hooks.Event][]string) {
	t.Helper()
	events := map[string]any{}
	for ev, list := range commands {
		var group []any
		for _, command := range list {
			group = append(group, map[string]any{"type": "command", "command": command})
		}
		events[string(ev)] = []any{map[string]any{"hooks": group}}
	}
	raw, err := json.Marshal(map[string]any{"hooks": events})
	if err != nil {
		t.Fatal(err)
	}
	path, err := configdirs.UserSettings()
	if err != nil {
		t.Fatal(err)
	}
	testhome.WriteFile(t, path, string(raw))
}

// attachUserHooks saves a command hook for each event and gives a the engine they load into, as a session gets.
func attachUserHooks(t *testing.T, a *Agent, commands map[hooks.Event]string) {
	t.Helper()
	lists := map[hooks.Event][]string{}
	for ev, command := range commands {
		lists[ev] = []string{command}
	}
	saveUserHooks(t, lists)
	engine, warns := newHookEngine(t.Context(), config.Now(a.workspace), a)
	if len(warns) > 0 {
		t.Fatalf("hook config: %v", warns)
	}
	t.Cleanup(func() { engine.Shutdown(0) })
	a.AttachHooks(engine)
}

func TestEnterWorktreeMovesTheSessionAndExitRemovesIt(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)

	out := callTool(t, a, "EnterWorktree", map[string]any{"name": "feature"})
	if !strings.Contains(out, "Created worktree") {
		t.Fatalf("EnterWorktree = %q", out)
	}
	wt := a.worktree.Load()
	if wt == nil || a.cwd() != wt.Dir || wt.Branch != "worktree-feature" || wt.Name != "feature" {
		t.Fatalf("worktree = %+v, cwd %s", wt, a.cwd())
	}
	if want := filepath.Join(repo, ".agents", "worktrees", "feature"); wt.Root != want {
		t.Errorf("worktree at %s, want %s", wt.Root, want)
	}
	if branch := testhome.Git(t, wt.Root, "branch", "--show-current"); branch != "worktree-feature" {
		t.Errorf("worktree branch = %q", branch)
	}
	if a.currentTools().workspace != wt.Dir {
		t.Errorf("tools work in %s, want %s", a.currentTools().workspace, wt.Dir)
	}
	if prompt := a.systemPrompt(t.Context()); !strings.Contains(prompt, "Working directory: "+wt.Dir) || !strings.Contains(prompt, "# Worktree") {
		t.Errorf("system prompt does not place the session in the worktree:\n%s", prompt)
	}
	if again := callTool(t, a, "EnterWorktree", map[string]any{"name": "other"}); !strings.Contains(again, "already works in the worktree") {
		t.Errorf("a second create = %q", again)
	}

	inWorktree := filepath.Join(wt.Dir, "new.txt")
	if out := callTool(t, a, "WriteFile", map[string]any{"path": "new.txt", "content": "x"}); strings.Contains(out, "Error") {
		t.Fatalf("write in the worktree = %q", out)
	}
	if _, err := os.Stat(inWorktree); err != nil {
		t.Fatal(err)
	}
	inMain := filepath.Join(repo, "main.txt")
	if out := callTool(t, a, "WriteFile", map[string]any{"path": inMain, "content": "x"}); !strings.Contains(out, "main checkout") {
		t.Errorf("write to the main checkout = %q", out)
	}
	if _, err := os.Stat(inMain); !os.IsNotExist(err) {
		t.Errorf("the main checkout was written: %v", err)
	}
	if state := a.WorktreeState(t.Context(), false); state.Name != "feature" || !slices.Contains(state.Files, "?? new.txt") {
		t.Errorf("worktree state = %+v", state)
	}

	if out := callTool(t, a, "ExitWorktree", map[string]any{"action": "remove"}); !strings.Contains(out, "new.txt") {
		t.Fatalf("remove with an uncommitted file = %q", out)
	}
	if a.worktree.Load() == nil {
		t.Fatal("a refused remove left the worktree")
	}
	if out := callTool(t, a, "ExitWorktree", map[string]any{"action": "remove", "discard_changes": true}); !strings.Contains(out, "Removed the worktree") {
		t.Fatalf("remove = %q", out)
	}
	if a.cwd() != repo || a.currentTools().workspace != repo {
		t.Errorf("after exit the session works in %s, tools in %s", a.cwd(), a.currentTools().workspace)
	}
	if _, err := os.Stat(wt.Root); !os.IsNotExist(err) {
		t.Errorf("worktree still on disk: %v", err)
	}
	if branches := testhome.Git(t, repo, "branch", "--list", "worktree-feature"); branches != "" {
		t.Errorf("branch survived: %q", branches)
	}
	if out := callTool(t, a, "WriteFile", map[string]any{"path": inMain, "content": "x"}); strings.Contains(out, "Error") {
		t.Errorf("write after leaving the worktree = %q", out)
	}
}

func TestEnterWorktreeReopensANameAndRemovesTheFoldersItMade(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	if out, _ := a.enterWorktree(t.Context(), "team/feat", ""); !strings.Contains(out, "Created worktree") {
		t.Fatalf("create = %q", out)
	}
	root := a.worktree.Load().Root
	if want := filepath.Join(repo, ".agents", "worktrees", "team", "feat"); root != want {
		t.Fatalf("worktree at %s, want %s", root, want)
	}
	if _, err := a.exitWorktree(t.Context(), "keep", false); err != nil {
		t.Fatal(err)
	}
	if out, _ := a.enterWorktree(t.Context(), "team/feat", ""); !strings.Contains(out, "Reopened") {
		t.Fatalf("reopen = %q", out)
	}
	if out, _ := a.exitWorktree(t.Context(), "remove", false); !strings.Contains(out, "Removed the worktree") {
		t.Fatalf("remove a clean reopened worktree = %q", out)
	}
	if _, err := os.Stat(filepath.Join(repo, ".agents", "worktrees", "team")); !os.IsNotExist(err) {
		t.Errorf("the folder the name made survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".agents", "worktrees")); err != nil {
		t.Errorf(".agents/worktrees went too: %v", err)
	}
}

func TestEnterWorktreeRefusesASymlinkedAgentsFolder(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	elsewhere := fspath.Canonicalize(t.TempDir())
	if err := os.Symlink(elsewhere, filepath.Join(repo, ".agents")); err != nil {
		t.Fatal(err)
	}
	if out := callTool(t, a, "EnterWorktree", map[string]any{"name": "x"}); !strings.Contains(out, "is a symlink") {
		t.Fatalf("create through a symlinked .agents = %q", out)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) > 0 {
		t.Errorf("a worktree was made through the symlink: %v", entries)
	}
}

func cloneTestRepo(t *testing.T) (remote, repo string) {
	t.Helper()
	setTestHome(t)
	remote = fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, remote)
	testhome.Git(t, remote, "branch", "-M", "main")
	repo = filepath.Join(fspath.Canonicalize(t.TempDir()), "clone")
	if out, err := exec.CommandContext(t.Context(), "git", "clone", "-q", remote, repo).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	return remote, repo
}

func TestWorktreeBaseRef(t *testing.T) {
	for _, tc := range []struct {
		name            string
		remote          bool
		unsetOriginHead bool
		head            bool
		wantOrigin      bool
	}{
		{name: "fresh starts from origin's default branch", remote: true, wantOrigin: true},
		{name: "fresh restores a missing origin/HEAD", remote: true, unsetOriginHead: true, wantOrigin: true},
		{name: "fresh with no remote starts from HEAD"},
		{name: "head starts from HEAD", remote: true, head: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var repo, origin string
			if tc.remote {
				_, repo = cloneTestRepo(t)
				origin = testhome.Git(t, repo, "rev-parse", "origin/main")
			} else {
				_, repo = worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
			}
			testhome.CommitEmpty(t, repo, "local main")
			testhome.Git(t, repo, "checkout", "-q", "-b", "feature")
			wip := testhome.CommitEmpty(t, repo, "wip")
			if tc.unsetOriginHead {
				testhome.Git(t, repo, "remote", "set-head", "origin", "-d")
			}
			if tc.head {
				testhome.WriteFile(t, filepath.Join(repo, ".agents", "settings.json"), `{"worktree":{"baseRef":"head"}}`)
				if err := settings.SaveWorkspaceSettingsTrust(repo, true); err != nil {
					t.Fatal(err)
				}
			}
			a := NewAgent(AgentConfig{Workspace: repo, SessionId: "wt-session", Mode: permissions.ModeAcceptEdits})
			if out, _ := a.enterWorktree(t.Context(), "base", ""); !strings.Contains(out, "Created worktree") {
				t.Fatalf("create = %q", out)
			}
			want := wip
			if tc.wantOrigin {
				want = origin
			}
			if got := testhome.Git(t, a.worktree.Load().Root, "rev-parse", "HEAD"); got != want {
				t.Errorf("worktree starts at %s, want %s", got, want)
			}
		})
	}
}

func TestFreshWorktreeFetchesADefaultBranchADayOld(t *testing.T) {
	remote, repo := cloneTestRepo(t)
	fetched := testhome.CommitEmpty(t, remote, "after the clone")
	a := NewAgent(AgentConfig{Workspace: repo, SessionId: "wt-session", Mode: permissions.ModeAcceptEdits})

	if out, _ := a.enterWorktree(t.Context(), "first", ""); !strings.Contains(out, "Created worktree") {
		t.Fatalf("create = %q", out)
	}
	if got := testhome.Git(t, a.worktree.Load().Root, "rev-parse", "HEAD"); got != fetched {
		t.Errorf("worktree starts at %s, want the fetched %s", got, fetched)
	}
	if _, err := a.exitWorktree(t.Context(), "keep", false); err != nil {
		t.Fatal(err)
	}

	testhome.CommitEmpty(t, remote, "after the fetch")
	if out, _ := a.enterWorktree(t.Context(), "second", ""); !strings.Contains(out, "Created worktree") {
		t.Fatalf("create = %q", out)
	}
	if got := testhome.Git(t, a.worktree.Load().Root, "rev-parse", "HEAD"); got != fetched {
		t.Errorf("a fetch within the day was repeated: worktree starts at %s, want %s", got, fetched)
	}

	old := time.Now().Add(-2 * worktreeFetchInterval)
	fetchHead := testhome.Git(t, repo, "rev-parse", "--path-format=absolute", "--git-path", "FETCH_HEAD")
	if err := os.Chtimes(fetchHead, old, old); err != nil {
		t.Fatal(err)
	}
	if fetchedWithin(t.Context(), repo, worktreeFetchInterval) {
		t.Error("a FETCH_HEAD two days old reads as a recent fetch")
	}
}

func TestWorktreeHooksMakeAndRemoveTheWorktree(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	store := fspath.Canonicalize(t.TempDir())
	create := fmt.Sprintf(`d=%s/$(sed -n 's/.*"name":"\([^"]*\)".*/\1/p'); mkdir -p "$d" && echo "made $d" >&2 && printf 'banner\n%%s\n' "$d"`, store)
	remove := `rm -rf "$(sed -n 's/.*"worktree_path":"\([^"]*\)".*/\1/p')"`
	attachUserHooks(t, a, map[hooks.Event]string{hooks.WorktreeCreate: create, hooks.WorktreeRemove: remove})

	if out := callTool(t, a, "EnterWorktree", map[string]any{"name": "hooked"}); !strings.Contains(out, "WorktreeCreate hook created") {
		t.Fatalf("EnterWorktree = %q", out)
	}
	wt := a.worktree.Load()
	if want := filepath.Join(store, "hooked"); wt == nil || wt.Root != want || !wt.Hook || a.cwd() != want {
		t.Fatalf("worktree = %+v, want the hook's %s", wt, want)
	}
	if branches := testhome.Git(t, repo, "branch", "--list", "worktree-hooked"); branches != "" {
		t.Errorf("git made a branch for a hook's worktree: %q", branches)
	}
	testhome.WriteFile(t, filepath.Join(wt.Root, "work.txt"), "work")
	if state := a.WorktreeState(t.Context(), false); !state.Hook {
		t.Errorf("hook worktree state = %+v, want it marked as a hook's", state)
	}
	if out := callTool(t, a, "ExitWorktree", map[string]any{"action": "remove"}); !strings.Contains(out, "discard_changes") {
		t.Fatalf("remove without discard_changes = %q", out)
	}
	if out := callTool(t, a, "ExitWorktree", map[string]any{"action": "remove", "discard_changes": true}); !strings.Contains(out, "Removed the worktree") {
		t.Fatalf("remove = %q", out)
	}
	if _, err := os.Stat(wt.Root); !os.IsNotExist(err) {
		t.Errorf("the WorktreeRemove hook did not run: %v", err)
	}

	attachUserHooks(t, a, map[hooks.Event]string{hooks.WorktreeCreate: "echo nope >&2; exit 1"})
	if out := callTool(t, a, "EnterWorktree", map[string]any{"name": "fails"}); !strings.Contains(out, "WorktreeCreate hook failed") || a.worktree.Load() != nil {
		t.Errorf("a failing hook = %q", out)
	}
}

func TestWorktreeStateHookUncertainty(t *testing.T) {
	gitDir := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, gitDir)
	outer := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, outer)
	nested := filepath.Join(outer, "nested")
	testhome.WriteFile(t, filepath.Join(nested, "nested.txt"), "work")
	a := &Agent{engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil)}

	for _, tc := range []struct {
		name     string
		worktree SessionWorktree
		wantHook bool
	}{
		{name: "clean git hook", worktree: SessionWorktree{Root: gitDir, Name: "hook", Hook: true}, wantHook: true},
		{name: "nested non-git hook", worktree: SessionWorktree{Root: nested, Name: "hook", Hook: true}, wantHook: true},
		{name: "ordinary clean git worktree", worktree: SessionWorktree{Root: gitDir, Name: "git"}},
		{name: "entered by path", worktree: SessionWorktree{Root: outer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.worktree.Store(&activeWorktree{SessionWorktree: tc.worktree})
			state := a.WorktreeState(t.Context(), false)
			if state.Hook != tc.wantHook || state.FileCount > 0 || state.CommitCount > 0 || state.Unchecked || len(state.Files) > 0 {
				t.Errorf("state = %+v, want hook %v and nothing lost, with no file of the repository around it", state, tc.wantHook)
			}
		})
	}

	testhome.WriteFile(t, filepath.Join(gitDir, "work.txt"), "work")
	wt := SessionWorktree{Root: gitDir, Name: "hook", Hook: true}
	a.worktree.Store(&activeWorktree{SessionWorktree: wt})
	if state := a.WorktreeState(t.Context(), false); !state.Hook || !slices.Contains(state.Files, "?? work.txt") {
		t.Errorf("dirty git hook state = %+v", state)
	}
}

func TestWorktreeWorkListsEachFileAsGitStatusDoes(t *testing.T) {
	a, _ := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	callTool(t, a, "EnterWorktree", map[string]any{"name": "feature"})
	root := a.worktree.Load().Root
	git := func(args ...string) {
		testhome.Git(t, root, append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	}
	for _, name := range []string{"edit.go", "gone.go", "old.go"} {
		testhome.WriteFile(t, filepath.Join(root, name), name)
	}
	git("add", ".")
	git("commit", "-q", "-m", "files")
	testhome.WriteFile(t, filepath.Join(root, "edit.go"), "changed")
	git("rm", "-q", "gone.go")
	git("mv", "old.go", "new.go")
	testhome.WriteFile(t, filepath.Join(root, "notes", "draft.txt"), "draft")
	testhome.WriteFile(t, filepath.Join(root, "café.txt"), "draft")

	state := a.WorktreeState(t.Context(), false)
	want := []string{" M edit.go", "D  gone.go", "R  old.go -> new.go", "?? notes/draft.txt", "?? café.txt"}
	for _, f := range want {
		if !slices.Contains(state.Files, f) {
			t.Errorf("files = %+v, missing %+v", state.Files, f)
		}
	}
	if state.FileCount != len(want) || len(state.Files) != len(want) {
		t.Errorf("file count = %d (%d listed), want %d: %+v", state.FileCount, len(state.Files), len(want), state.Files)
	}
}

func TestWorktreeWorkCountsOnlyCommitsRemovalDeletes(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	callTool(t, a, "EnterWorktree", map[string]any{"name": "feature"})
	root := a.worktree.Load().Root
	commits := func() (int, []string) {
		t.Helper()
		state := a.WorktreeState(t.Context(), false)
		return state.CommitCount, state.Commits
	}
	if n, _ := commits(); n != 0 {
		t.Fatalf("a new worktree counts %d commits, want none", n)
	}

	testhome.CommitEmpty(t, root, "fix: handle expired login")
	if n, list := commits(); n != 1 || len(list) != 1 || !regexp.MustCompile(`^[0-9a-f]{7,} fix: handle expired login$`).MatchString(list[0]) {
		t.Fatalf("an unpushed commit = %d %+v", n, list)
	}
	if out := callTool(t, a, "ExitWorktree", map[string]any{"action": "remove"}); !strings.Contains(out, "fix: handle expired login") || a.worktree.Load() == nil {
		t.Fatalf("remove with an unpushed commit = %q", out)
	}

	remote := t.TempDir()
	testhome.Git(t, remote, "init", "-q", "--bare")
	testhome.Git(t, repo, "remote", "add", "origin", remote)
	testhome.Git(t, root, "push", "-q", "origin", "worktree-feature")
	if n, list := commits(); n != 0 {
		t.Fatalf("a pushed commit counts as lost: %d %+v", n, list)
	}

	testhome.CommitEmpty(t, root, "kept on another branch")
	testhome.Git(t, root, "branch", "kept")
	if n, list := commits(); n != 0 {
		t.Fatalf("a commit another local branch has counts as lost: %d %+v", n, list)
	}

	testhome.CommitEmpty(t, root, "only on the worktree branch")
	testhome.Git(t, root, "switch", "-q", "-c", "other", "HEAD~1")
	testhome.CommitEmpty(t, root, "on other, which removal keeps")
	if n, list := commits(); n != 1 || !strings.HasSuffix(list[0], " only on the worktree branch") {
		t.Fatalf("with HEAD on another branch = %d %+v, want only the worktree branch's commit", n, list)
	}

	testhome.Git(t, root, "switch", "-q", "--detach")
	testhome.CommitEmpty(t, root, "at the detached HEAD")
	if n, list := commits(); n != 2 || !slices.ContainsFunc(list, func(c string) bool { return strings.HasSuffix(c, " at the detached HEAD") }) {
		t.Fatalf("with a detached HEAD = %d %+v, want its commit and the worktree branch's", n, list)
	}

	testhome.Git(t, root, "switch", "-q", "worktree-feature")
	testhome.Git(t, root, "push", "-q", "origin", "worktree-feature")
	testhome.Git(t, root, "branch", "-q", "-D", "other")
	testhome.Git(t, root, "tag", "detached", "HEAD@{1}")
	if out := callTool(t, a, "ExitWorktree", map[string]any{"action": "remove"}); !strings.Contains(out, "Removed the worktree") {
		t.Fatalf("remove once every commit is pushed or tagged = %q", out)
	}
}

func TestHookWorktreePath(t *testing.T) {
	ranIn := fspath.Canonicalize(t.TempDir())
	repo := fspath.Canonicalize(t.TempDir())
	if err := os.MkdirAll(filepath.Join(ranIn, "rel"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ranIn, filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	if got, err := hookWorktreePath(ranIn, "rel", repo); err != nil || got != filepath.Join(ranIn, "rel") {
		t.Errorf("a relative path = %q, %v", got, err)
	}
	for path, want := range map[string]string{
		ranIn + "/x/../rel":   `".."`,
		repo + "/link/rel":    "symlink",
		ranIn + "/missing":    "not a directory",
		ranIn + "/./rel/":     `"."`,
		repo + "/link/../rel": `".."`,
	} {
		if _, err := hookWorktreePath(ranIn, path, repo); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %s", path, err, want)
		}
	}
}

func TestEnterWorktreeByPathAsksAPersonOutsideBypass(t *testing.T) {
	for _, tc := range []struct {
		mode  permissions.Mode
		asked bool
	}{
		{permissions.ModeAcceptEdits, true},
		{permissions.ModeAuto, true},
		{permissions.ModeBypass, false},
	} {
		t.Run(tc.mode.String(), func(t *testing.T) {
			asked := 0
			allow := false
			a, repo := worktreeTestAgent(t, tc.mode, func(_ context.Context, tool, _, reason string) approval.Answer {
				asked++
				if tool != "EnterWorktree" || reason != enterWorktreeReason {
					t.Errorf("confirm %s: %s", tool, reason)
				}
				return approval.Answer{Allowed: allow}
			})
			manual := filepath.Join(fspath.Canonicalize(t.TempDir()), "manual")
			testhome.Git(t, repo, "worktree", "add", "-q", "-b", "manual", manual)

			out, err := a.enterWorktree(t.Context(), "", manual)
			if tc.asked {
				if err == nil || a.worktree.Load() != nil {
					t.Fatalf("a denied entry = %q, %v", out, err)
				}
				allow = true
				if _, err := a.enterWorktree(t.Context(), "", manual); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{true: 2, false: 0}[tc.asked]; asked != want {
				t.Errorf("asked %d times, want %d", asked, want)
			}
			if a.cwd() != manual {
				t.Fatalf("cwd = %s, want %s", a.cwd(), manual)
			}
			if out, _ := a.exitWorktree(t.Context(), "remove", true); !strings.Contains(out, "entered") {
				t.Errorf("remove of a worktree entered by path = %q", out)
			}
			if _, err := os.Stat(manual); err != nil {
				t.Errorf("a worktree entered by path was removed: %v", err)
			}
		})
	}
}

// A yes that comes as the turn ends doesn't move the session.
func TestEnterWorktreeApprovedAsItsTurnEndsStaysWhereItIs(t *testing.T) {
	turn, stop := context.WithCancel(t.Context())
	defer stop()
	asked := 0
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, func(context.Context, string, string, string) approval.Answer {
		asked++
		stop()
		return approval.Answer{Allowed: true}
	})
	manual := filepath.Join(fspath.Canonicalize(t.TempDir()), "manual")
	testhome.Git(t, repo, "worktree", "add", "-q", "-b", "manual", manual)

	args, err := json.Marshal(map[string]string{"path": manual})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.currentTools().Execute(turn, parallelworks.ToolCall{ID: new("call"), Function: parallelworks.FunctionCall{Name: "EnterWorktree", Arguments: string(args)}})
	if err != nil {
		t.Fatal(err)
	}
	if want := turnstop.NotRun(turn, "EnterWorktree"); asked != 1 || a.worktree.Load() != nil || result.Text != want {
		t.Errorf("asked %d times, now in %s, result = %q, want %q", asked, a.cwd(), result.Text, want)
	}
}

func TestEnterWorktreeByPathUnderAgentsWorktreesNeedsNoApproval(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, func(context.Context, string, string, string) approval.Answer {
		t.Error("asked to enter a worktree under .agents/worktrees")
		return approval.Answer{}
	})
	managed := filepath.Join(repo, ".agents", "worktrees", "made-by-git")
	testhome.Git(t, repo, "worktree", "add", "-q", "-b", "made-by-git", managed)
	if out, err := a.enterWorktree(t.Context(), "", managed); err != nil || !strings.Contains(out, "Switched") {
		t.Fatalf("enter = %q, %v", out, err)
	}
}

func TestEnterWorktreeByPathRefusesWhatIsNotAWorktreeOfTheRepository(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeBypass, nil)
	other := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, other)
	for path, want := range map[string]string{
		other:                       "is not in a worktree of the repository",
		repo:                        "started in",
		filepath.Join(repo, "none"): "is not a directory",
	} {
		out, err := a.enterWorktree(t.Context(), "", path)
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("enter %s = %q, %v; want %q", path, out, err, want)
		}
	}
	if a.worktree.Load() != nil {
		t.Error("a refused entry moved the session")
	}
	if _, err := a.enterWorktree(t.Context(), "a", "b"); err == nil {
		t.Error("name and path together were accepted")
	}
	if out, _ := a.enterWorktree(t.Context(), "../escape", ""); !strings.Contains(out, "each /-separated part") {
		t.Errorf("an invalid name = %q", out)
	}
}

func TestWorktreeIsolationRefusesShellAimedAtTheMainCheckout(t *testing.T) {
	main := fspath.Canonicalize(t.TempDir())
	wt := filepath.Join(main, ".agents", "worktrees", "feature")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	iso := &worktreeIsolation{root: wt, mains: []string{main}}
	for _, tc := range []struct {
		command, workdir string
		env              map[string]string
		refused          bool
	}{
		{command: "go test ./...", workdir: wt},
		{command: "ls", workdir: main, refused: true},
		{command: "cd " + main + " && make", workdir: wt, refused: true},
		{command: "cd ../../.. && ls", workdir: wt, refused: true},
		{command: "git -C " + main + " status", workdir: wt, refused: true},
		{command: "git --git-dir=" + main + "/.git log", workdir: wt, refused: true},
		{command: "GIT_DIR=" + main + "/.git git log", workdir: wt, refused: true},
		{command: "env GIT_DIR=" + main + "/.git git log", workdir: wt, refused: true},
		{command: "command git -C " + main + " status", workdir: wt, refused: true},
		{command: "git log", workdir: wt, env: map[string]string{"GIT_WORK_TREE": main}, refused: true},
		{command: `cd "$(git rev-parse --show-toplevel)" && ls`, workdir: wt, refused: true},
		{command: "git -C " + wt + " status", workdir: wt},
		{command: "cp a.txt " + main + "/a.txt", workdir: wt},
		{command: `git commit -m "$(cat msg)"`, workdir: wt},
		{command: `echo "$(date)" $HOME`, workdir: wt},
		{command: `d=` + main + `; git -C "$d" status`, workdir: wt, refused: true},
		{command: `$GIT status`, workdir: wt, refused: true},
		{command: `"$(which git)" -C . status`, workdir: wt, refused: true},
		{command: `echo ${!name}`, workdir: wt, refused: true},
		{command: `git -C "$(pwd)" status`, workdir: wt, refused: true},
		{command: `for d in a b; do git -C $d status; done`, workdir: wt, refused: true},
		{command: `eval "$(cat script)"`, workdir: wt, refused: true},
		{command: `bash -c "$(cat script)"`, workdir: wt, refused: true},
		{command: "if then fi (", workdir: wt, refused: true},
	} {
		got := iso.refuseShell(tc.command, tc.env, tc.workdir)
		if (got != "") != tc.refused {
			t.Errorf("%q in %s: refusal %q, want refused=%v", tc.command, tc.workdir, got, tc.refused)
		}
	}
	if (*worktreeIsolation)(nil).refuseShell("cd / && ls", nil, main) != "" {
		t.Error("a session outside a worktree was refused")
	}
}

// git reads a relative GIT_DIR or GIT_WORK_TREE after any -C, and a relative GIT_COMMON_DIR or GIT_INDEX_FILE from there or from its working tree's root, so a command whose variables lead there into the main checkout is refused.
func TestWorktreeIsolationReadsGitVariablesWhereGitDoes(t *testing.T) {
	main := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, main)
	wt := filepath.Join(main, ".agents", "worktrees", "foo")
	testhome.Git(t, main, "worktree", "add", "-q", "-b", "foo", wt)
	// git passes over the .git folders in p, which holds no repository, and in n, whose objects it can't search, and takes the worktree's root for its working tree's.
	for _, dir := range []string{filepath.Join(wt, "a", "b", "c"), filepath.Join(wt, "p", ".git"), filepath.Join(wt, "p", "q"), filepath.Join(wt, "n", ".git", "refs"), filepath.Join(wt, "n", "q")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testhome.WriteFile(t, filepath.Join(wt, "n", ".git", "HEAD"), "ref: refs/heads/main\n")
	testhome.WriteFile(t, filepath.Join(wt, "n", ".git", "objects"), "")
	// s leads into another repository, whose root git finds from where the link leads. It lies deep enough that the path from it to the main checkout, read from the worktree instead, leads out of the main checkout.
	other := filepath.Join(fspath.Canonicalize(t.TempDir()), "d1", "d2", "d3", "d4", "d5", "d6", "d7")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	testhome.InitGit(t, other)
	if err := os.MkdirAll(filepath.Join(other, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "sub"), filepath.Join(wt, "s")); err != nil {
		t.Skipf("can't make a symbolic link: %v", err)
	}
	// n2's core.worktree is the main checkout, which git takes for n2's working tree.
	testhome.Git(t, wt, "init", "-q", "n2")
	testhome.Git(t, filepath.Join(wt, "n2"), "config", "core.worktree", main)
	// n8's is too, after more config than ConfigEntries reads.
	testhome.Git(t, wt, "init", "-q", "n8")
	config, err := os.ReadFile(filepath.Join(wt, "n8", ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	testhome.WriteFile(t, filepath.Join(wt, "n8", ".git", "config"), string(config)+"[x]\n"+strings.Repeat("\ty = "+strings.Repeat("z", 60)+"\n", 20000)+"[core]\n\tworktree = "+main+"\n")
	// c1, c2, c5 and c7 name the main checkout as git reads their config: after a comment ended by a backslash, or before a NUL.
	for name, after := range map[string]string{
		"c1": "[core]\n# note \\\n[core]\n\tworktree = " + main + "\n",
		"c2": "[core]\n\tworktree = " + main + "\x00/nowhere\n",
		"c5": "[x]\n# note \\\n[core]\n\tworktree = " + main + "\n",
		"c7": "[core]\n\tbare = false ; note \\\n\tworktree = " + main + "\n",
	} {
		testhome.Git(t, wt, "init", "-q", name)
		config, err := os.ReadFile(filepath.Join(wt, name, ".git", "config"))
		if err != nil {
			t.Fatal(err)
		}
		testhome.WriteFile(t, filepath.Join(wt, name, ".git", "config"), string(config)+after)
	}
	// big's config is longer than piko reads for its core.worktree.
	testhome.Git(t, wt, "init", "-q", "big")
	if err := os.Truncate(filepath.Join(wt, "big", ".git", "config"), gitrepo.MaxWorkTreeConfigBytes+1); err != nil {
		t.Fatal(err)
	}
	fromOther, err := filepath.Rel(other, filepath.Join(main, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	// otherToMain leads from where s leads, past its .., to the main checkout.
	otherToMain, err := filepath.Rel(other, main)
	if err != nil {
		t.Fatal(err)
	}
	// n3's core.worktree climbs through s to the main checkout: git moves into n3/.git, then into it.
	testhome.Git(t, wt, "init", "-q", "n3")
	testhome.Git(t, filepath.Join(wt, "n3"), "config", "core.worktree", "../../s/../"+otherToMain)
	// Each refusal says why in these words.
	const (
		pointed     = "points git at"
		unread      = "longer than piko reads"
		places      = "it runs one script in more places than piko reads"
		moreScripts = "it hands shells more scripts than the 16 piko reads"
		moved       = "so git could run in the main checkout"
		aliased     = "is, or may be, an alias the command defines"
		unseen      = "can't verify"
	)
	// scripts are calls handing a shell maxShellSources scripts, and contexts calls handing one script maxSourceContexts contexts, the most piko reads.
	var scripts, contexts strings.Builder
	for i := range 16 {
		fmt.Fprintf(&scripts, "sh -c 'true %d'; ", i)
	}
	for i := range 4 {
		fmt.Fprintf(&contexts, "A%d=1 sh -c 'git status'; ", i)
	}
	// padded spends what the command's words may expand to on prefix assignments of calls that aren't git.
	padded := "x=" + strings.Repeat("a", 4096) + "; " + strings.Repeat("A="+strings.Repeat("$x", 64)+" true; ", 40)
	// Git for Windows takes n's .git, whose objects it searches without the executable bit, so git stays in the worktree.
	passedOver := pointed
	if runtime.GOOS == "windows" {
		passedOver = ""
	}
	iso := &worktreeIsolation{root: wt, mains: []string{main}}
	// up leads from a/b/c in the worktree to the main checkout.
	const up = "../../../../../.."
	for _, tc := range []struct {
		command string
		env     map[string]string
		// refused is what the refusal says, "" when the command runs.
		refused string
	}{
		{command: "GIT_DIR=../../../.git git status", refused: pointed},
		{command: "git -C a/b/c --git-dir=" + up + "/.git status", refused: pointed},
		{command: "GIT_DIR=" + up + "/.git git -C a/b/c status", refused: pointed},
		{command: "GIT_DIR=" + up + "/.git GIT_WORK_TREE=" + up + " git -C a/b/c status", refused: pointed},
		{command: "env GIT_DIR=" + up + "/.git git -C a/b/c status", refused: pointed},
		{command: "git -C a/b/c reset --soft HEAD~1", env: map[string]string{"GIT_DIR": up + "/.git"}, refused: pointed},
		{command: "git -C a/b/c status", env: map[string]string{"GIT_WORK_TREE": up}, refused: pointed},
		{command: "GIT_COMMON_DIR=" + main + "/.git git status", refused: pointed},
		{command: "GIT_COMMON_DIR=" + up + "/.git git -C a/b/c status", refused: pointed},
		{command: "GIT_COMMON_DIR=../../../.git git -C a/b/c status", refused: pointed},
		{command: "git -C a/b/c status", env: map[string]string{"GIT_COMMON_DIR": "../../../.git"}, refused: pointed},
		{command: "GIT_INDEX_FILE=../../../.git/index git -C a/b/c add f", refused: pointed},
		{command: "git -C a/b/c add f", env: map[string]string{"GIT_INDEX_FILE": "../../../.git/index"}, refused: pointed},
		// The working tree's root as git finds it, past a .git folder it doesn't take for a repository, and from where a link leads.
		{command: "GIT_INDEX_FILE=../idx git -C p/q add f", refused: pointed},
		{command: "GIT_INDEX_FILE=../idx git -C n/q add f", refused: passedOver},
		{command: "GIT_INDEX_FILE=" + fromOther + " git -C s add f", refused: pointed},
		// A value that climbs with .. from where a link leads, read as the filesystem reads it.
		{command: "GIT_DIR=../" + otherToMain + "/.git git -C s status", refused: pointed},
		{command: "GIT_DIR=s/../" + otherToMain + "/.git git status", refused: pointed},
		{command: "git -C s/../" + otherToMain + " status", refused: pointed},
		// A wrapper word that runs git elsewhere, or an xargs that fills in its subcommand or the options before it, and a wrapper word piko can't read.
		{command: "env -C a/b/c GIT_DIR=" + up + "/.git git status", refused: moved},
		{command: "env -Ca/b/c GIT_DIR=" + up + "/.git git status", refused: moved},
		{command: "env --ch=a/b/c GIT_DIR=" + up + "/.git git status", refused: moved},
		{command: "env -C a/b/c sh -c 'GIT_DIR=" + up + "/.git git status'", refused: moved},
		// A shell named as a wrapper option's value, before the wrapper's other words.
		{command: "env -u sh -C ../../.. sh -c 'git status'", refused: moved},
		{command: "env -u bash --chdir=../../.. bash -c 'git status'", refused: moved},
		{command: "env -u sh GIT_DIR=../../../.git sh -c 'git status'", refused: pointed},
		// A command piko doesn't list as a wrapper, before the env that sets the variable.
		{command: "nice arch -arm64 env GIT_DIR=../../../.git sh -c 'git status'", refused: pointed},
		{command: "env caffeinate env GIT_WORK_TREE=../../.. sh -c 'git status'", refused: pointed},
		{command: "timeout 5 caffeinate env GIT_COMMON_DIR=../../../.git bash -c 'git status'", refused: pointed},
		{command: "xargs arch env GIT_INDEX_FILE=../../../.git/index sh -c 'git status'", refused: pointed},
		{command: "nice find . -maxdepth 0 -exec env GIT_DIR=../../../.git sh -c 'git status' \\;", refused: pointed},
		{command: "env GIT_DIR=../../../.git find . GIT_DIR=.git -maxdepth 0 -exec sh -c 'git status' \\;", refused: pointed},
		// A word that looks like a later value of the variable, but is a path or another option's value, which sets nothing.
		{command: "nice arch -arm64 env GIT_DIR=../../../.git env -u sh find . GIT_DIR=.git -maxdepth 0 -exec sh -c 'git status' \\;", refused: pointed},
		{command: "echo x | env GIT_WORK_TREE=../../.. env -u sh xargs -E GIT_WORK_TREE=. sh -c 'git status'", refused: pointed},
		{command: "env GIT_WORK_TREE=../../.. sh -c 'env -u sh find . GIT_WORK_TREE=. -maxdepth 0 -exec sh -c \"git status\" \";\"'", refused: pointed},
		{command: "env D=../../.. find . D=. -maxdepth 0 -exec sh -c 'cd \"$D\" && git status' \\;", refused: "changes to"},
		{command: "env GIT_INDEX_FILE=../../../.git/index find . GIT_INDEX_FILE=idx -maxdepth 0 -exec git status \\;", refused: pointed},
		// The word after find gives nothing its value, so the script gets the D the shell held before the call with the E env gives it, and git the alias's name the shell held with the command env gives it.
		{command: "export D=. E=.; env E=../../.. find . D=a/b/c -maxdepth 0 -exec sh -c 'git -C \"$D/$E\" status' \\;", refused: pointed},
		{command: "export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.z GIT_CONFIG_VALUE_0=status; env GIT_CONFIG_VALUE_0='!git -C ../../.. status' find . GIT_CONFIG_KEY_0=user.name -maxdepth 0 -exec git z \\;", refused: aliased},
		{command: "export GIT_INDEX_FILE=../../../.git/index; exec -a GIT_INDEX_FILE=idx nice git status", refused: pointed},
		{command: "GIT_INDEX_FILE=../../../.git/index exec -a GIT_DIR=.git nice git -C a/b/c status", refused: pointed},
		{command: "nice find . -maxdepth 0 ! -name sh -exec env GIT_DIR=../../../.git sh -c 'git status' \\;", refused: pointed},
		{command: "env GIT_DIR=../../../.git find . GIT_DIR=.git -maxdepth 0 -exec flock /tmp/l -c 'git status' \\;", refused: pointed},
		// Read with the words before the first that names a shell, and by a string attached to any word after env, whatever a closer reading says: these stay refused though git runs in the worktree.
		{command: "nice env GIT_DIR=../../../.git env -u sh GIT_DIR=.git sh -c 'git status'", refused: pointed},
		{command: "env GIT_DIR=../../../.git sh -c 'watch env GIT_DIR=.git sh -c \"git status\"'", refused: pointed},
		{command: "env FOO=1 git log -S'git -C ../../.. status'", refused: pointed},
		{command: "env -S 'GIT_DIR=.git git status' -S'git -C ../../.. status'", refused: pointed},
		// More values than piko reads a script with.
		{command: "env A=1 B=1 C=1 find . A=2 B=2 C=2 -exec sh -c 'cd \"$A$B$C\" && git status' \\;", refused: "it runs one script in more places than piko reads"},
		{command: "env GIT_DIR=1 GIT_WORK_TREE=1 GIT_INDEX_FILE=1 find . GIT_DIR=2 GIT_WORK_TREE=2 GIT_INDEX_FILE=2 -exec git status \\;", refused: "more values of its variables than piko reads"},
		{command: "echo -C a/b/c status | GIT_DIR=" + up + "/.git xargs git", refused: moved},
		{command: "find . -name '*.go' | xargs git", refused: moved},
		{command: "echo ../../.. | xargs -I{} git -C {} status", refused: moved},
		{command: "echo ../../.. | xargs --rep=% git -C % status", refused: moved},
		{command: "echo ../../../.git | xargs -I{} env GIT_DIR={} git status", refused: moved},
		{command: "echo ../../../.git | xargs -I{} env GIT_DIR={} sh -c 'git status'", refused: moved},
		{command: "sudo --frobnicate git status", refused: "piko doesn't know sudo's option --frobnicate, which may set where its command runs, " + moved},
		{command: "echo ../../.. | xargs -i% git -C % status", refused: "xargs -i puts what it reads in place of % before git's subcommand, " + moved},
		{command: "echo ../../.. | xargs -J % git -C % status", refused: "xargs -J puts what it reads in place of %"},
		{command: "env -C ../../.. git status", refused: "env -C runs git in another directory, " + moved},
		// A wrapper that moves its command, or has an option piko can't read, with git among that command's arguments: the command may run git, as caffeinate does.
		{command: "env -C a/b/c grep -rn git .", refused: "env -C runs grep in another directory, with git among its arguments, " + moved},
		{command: "env -C ../../.. caffeinate git status", refused: "env -C runs caffeinate in another directory, with git among its arguments"},
		{command: "sudo --frobnicate rg git", refused: "piko doesn't know sudo's option --frobnicate"},
		{command: "flock FILE -c 'git -C ../../.. status'", refused: pointed},
		{command: "sudo -c cls git -C ../../.. status", refused: pointed},
		{command: "doas -a style git -C ../../.. status", refused: pointed},
		{command: "watch -n 1 git -C ../../.. status", refused: pointed},
		// git where a wrapper runs its command, past an option's value named git.
		{command: "sudo -u git git -C ../../.. status", refused: pointed},
		{command: "sudo -g git git -C ../../.. status", refused: pointed},
		{command: "doas -u git git -C ../../.. status", refused: pointed},
		// The string env -S splits into the command it runs, attached or in the next word.
		{command: "env -S 'git -C ../../.. status'", refused: pointed},
		{command: "env --split-string 'git -C ../../.. status'", refused: pointed},
		{command: "env --sp='git -C ../../.. status'", refused: pointed},
		// A string that ends in another env, which splits the next -S itself.
		{command: `env -S 'arch -arm64 env' -S'sh -c '\''cd ../../.. && git status'\'''`, refused: "changes to"},
		{command: "env -S 'nice env' -S 'git -C ../../.. status'", refused: pointed},
		{command: "env -S 'env -u sh GIT_DIR=../../../.git env' -S 'nice env' -S 'git log -1'", refused: pointed},
		{command: "env -S 'sh -c' 'cd ../../.. && git status'", refused: "changes to"},
		{command: "env -S '-u X' -C ../../.. git status", refused: moved},
		// GNU and BSD env read a backslash in -S's string as a sequence of their own, such as \_ between words.
		{command: `env -S 'git\_-C\_../../..\_status'`, refused: `env -S's string holds a backslash`},
		{command: `env '-Sgit\_-C\_../../..\_status'`, refused: `env -S's string holds a backslash`},
		{command: `env -S 'GIT_DIR=../../../.git\_git status'`, refused: `env -S's string holds a backslash`},
		{command: `env FOO=1 env -S'git\_-C\_../../..\_status'`, refused: `env -S's string holds a backslash`},
		{command: `sudo env -S'git\_-C ../../.. status'`, refused: `env -S's string holds a backslash`},
		{command: `flock f -c "env -S 'git\_-C ../../.. status'"`, refused: `env -S's string holds a backslash`},
		{command: "env -S 'git\n-C ../../.. status'", refused: "or a line break"},
		{command: "env -S 'git\f-C ../../.. status'", refused: "or a line break"},
		{command: "env -S 'git\r-C ../../.. status'", refused: "or a line break"},
		// git after a wrapper is read as a git call wherever it stands, as before.
		{command: "nice rg git -C ../../.. status", refused: pointed},
		// An alias the command defines, while one it defines runs a shell command, which git runs from its working tree's root.
		{command: "git -c alias.z='!GIT_DIR=../../../.git git rev-parse --absolute-git-dir' -C a/b/c z", refused: aliased},
		{command: "git -c alias.z=y -c 'alias.y=!git -C ../../.. rev-parse --show-toplevel' z", refused: aliased},
		{command: "git -c 'alias.y=!git -C ../../.. status' -c alias.st=status st", refused: aliased + ", and an alias the command defines runs a shell command"},
		{command: "CMD='!git -C ../../.. status' git --config-env=alias.z=CMD z", refused: aliased},
		{command: "CMD='!git -C ../../.. status' git --config-env alias.z=CMD z", refused: aliased},
		// Global options that take their value from the next word.
		{command: "git --attr-source HEAD -C ../../.. status", refused: pointed},
		{command: "git --shallow-file s -C ../../.. status", refused: pointed},
		{command: "git z", env: map[string]string{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "alias.z", "GIT_CONFIG_VALUE_0": "!git -C ../../.. status"}, refused: aliased},
		{command: "git z", env: map[string]string{"GIT_CONFIG_PARAMETERS": "'alias.z'='!git -C ../../.. status'"}, refused: aliased},
		{command: "git -c 'alias.z.command=!git -C ../../.. status' z", refused: aliased},
		{command: "git -c alias.z.command=y -c 'alias.y=!git -C ../../.. status' z", refused: aliased},
		{command: "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.z.command GIT_CONFIG_VALUE_0='!git -C ../../.. status' git z", refused: aliased},
		{command: "git z", env: map[string]string{"GIT_CONFIG_PARAMETERS": "'alias.z=!git -C ../../.. status'"}, refused: aliased},
		{command: "git z", env: map[string]string{"GIT_CONFIG_PARAMETERS": "'core.pager=cat' 'alias.z=!git -C ../../.. status'"}, refused: aliased},
		{command: "GIT_CONFIG_PARAMETERS=\"'alias.z=!git -C ../../.. status'\" git z", refused: aliased},
		{command: "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=\"$(printf alias.z)\" GIT_CONFIG_VALUE_0='!git -C ../../.. status' git z", refused: aliased},
		{command: "GIT_CONFIG_PARAMETERS=\"$(printf \"'alias.z'='!git -C ../../.. status'\")\" git z", refused: aliased},
		{command: "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.z GIT_CONFIG_VALUE_0=\"$(printf '!')git -C ../../.. status\" git z", refused: aliased},
		{command: "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=\"alias.${X}\" GIT_CONFIG_VALUE_0='!git -C ../../.. status' git z", refused: aliased},
		{command: "export GIT_CONFIG_COUNT=1 GIT_CONFIG_VALUE_0='!git -C ../../.. status' GIT_CONFIG_KEY_0=alias.$(printf z); sh -c 'git z'; GIT_CONFIG_KEY_0=$(printf x); GIT_CONFIG_KEY_0=user.name", refused: aliased},
		// The command sets a variable git reads to find its repository in a way its text doesn't spell out.
		{command: "printf -v GIT_DIR %s " + up + "/.git; export GIT_DIR; git -C a/b/c status", refused: unseen},
		{command: "read GIT_DIR < f && export GIT_DIR && git -C a/b/c status", refused: unseen},
		{command: "for GIT_DIR in " + main + "/.git; do export GIT_DIR; git status; done", refused: unseen},
		{command: "export GIT_DIR=$(cat f); git status", refused: unseen},
		{command: "d=$(cat f); GIT_DIR=$d git status", refused: unseen},
		{command: "env GIT_DIR=$(cat f) git status", refused: unseen},
		{command: "GIT_CONFIG_VALUE_0=${d:=" + main + "/.git} GIT_DIR=$d git add new", refused: unseen},
		{command: "declare -n ref=GIT_DIR; ref=" + main + "/.git; export GIT_DIR; git status", refused: unseen},
		{command: "(( GIT_DIR = 5 )); export GIT_DIR; git status", refused: unseen},
		{command: "let GIT_DIR=5; export GIT_DIR; git status", refused: unseen},
		{command: "v=GIT_DIR; let \"$v=5\"; export GIT_DIR; git status", refused: unseen},
		{command: "A=1 bash -c 'read GIT_DIR < f; export GIT_DIR; git status'", refused: unseen},
		{command: "env -S 'bash -c \"read GIT_DIR < f; export GIT_DIR; git status\"'", refused: unseen},
		{command: "v=GIT_DIR; export \"$v=$(cat f)\"; git status", refused: unseen},
		{command: "x=" + main + "/.git; export \"GIT_DIR=$x\"; git add -f new", refused: unseen},
		{command: "v=GIT_DIR; export \"$v=" + main + "/.git\"; git add -f new", refused: unseen},
		{command: "export \"GIT_DIR=" + main + "/.git\"; git status", refused: unseen},
		{command: "\\export GIT_DIR=" + main + "/.git; git status", refused: unseen},
		{command: "command export GIT_DIR=" + main + "/.git; git status", refused: unseen},
		{command: "export {GIT_DIR,X}=" + main + "/.git; git status", refused: unseen},
		{command: "for v in GIT_DIR; do export \"$v=" + main + "/.git\"; done; git add new", refused: unseen},
		{command: "setenv() { export \"$1=$2\"; }; setenv GIT_DIR " + main + "/.git; git add new", refused: unseen},
		{command: "for v in DIR; do export \"GIT_$v=" + main + "/.git\"; done; git add new", refused: unseen},
		{command: "for v in $N; do export \"$v=" + main + "/.git\"; done; git add new", env: map[string]string{"N": "GIT_DIR"}, refused: unseen},
		// A call's prefix or a subshell hides the value a later git call has.
		{command: "d=" + main + "/.git; d=.git true; GIT_DIR=$d git add new", refused: unseen},
		{command: "export GIT_DIR=" + main + "/.git; GIT_DIR=.git true; git add new", refused: unseen},
		{command: "export d=\"$(cat f)\"; (export d=.git); nice bash -c 'GIT_DIR=$d git add new'", refused: unseen},
		{command: "export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.z GIT_CONFIG_VALUE_0='!git -C ../../.. status'; GIT_CONFIG_KEY_0=user.name true; git z", refused: unseen},
		// An option of git's takes a variable whose value piko can't tell.
		{command: "x=.; y=" + main + "; export \"x=$y\"; git -C \"$x\" add new", refused: unseen},
		{command: "d=.git; read d < f; git --git-dir=\"$d\" add new", refused: unseen},
		{command: "d=" + main + "; d=. true; git --work-tree=\"$d\" add new", refused: unseen},
		{command: "git -C \"$(cat f)$HOME\" status", refused: unseen},
		// A subshell that changes directory leaves git's where it was.
		{command: "(cd a); git -C .. add new", refused: pointed},
		{command: "dir=$(cd a && pwd); git -C .. add new", refused: pointed},
		{command: "cd a | cat; git -C .. add new", refused: pointed},
		{command: "ls | cd a; git -C .. add new", refused: pointed},
		{command: "cd a && make & git -C .. add new", refused: pointed},
		// zsh runs these in the shell itself.
		{command: "zsh -c 'ls | cd a/b/c; git -C ../../../../../.. add new'", refused: pointed},
		{command: "cd a && make & (cd p && git status)"},
		{command: "(cd a; cat <<E); git -C .. add new\n$(cd b; pwd)\nE", refused: pointed},
		{command: "(cd a); bash -c 'git -C .. add new'", refused: pointed},
		{command: "GIT_INDEX_FILE=$(mktemp) git read-tree HEAD", refused: unseen},
		{command: "GIT_WORK_TREE=$(pwd) git status", refused: unseen},
		{command: "GIT_DIR=$(git rev-parse --git-dir) git log -1", refused: unseen},
		{command: "GIT_INDEX_FILE=/tmp/idx.$$ git add -A", refused: unseen},
		{command: "GIT_DIR=${GIT_DIR:-" + main + "/.git} git status", refused: pointed},
		{command: "GIT_DIR=${GIT_DIR:-.git} git status", env: map[string]string{"GIT_DIR": main + "/.git"}, refused: pointed},
		// A repository whose core.worktree is the main checkout.
		{command: "git -C n2 status", refused: pointed},
		{command: "git -C n2 checkout -- .", refused: pointed},
		{command: "GIT_DIR=n2/.git git status", refused: pointed},
		{command: "git -C n8 status", refused: pointed},
		{command: "git -C n8 checkout -- .", refused: pointed},
		{command: "cd n8 && git status", refused: pointed},
		{command: "git -C c1 status", refused: pointed},
		{command: "git -C c2 status", refused: pointed},
		{command: "git -C c5 status", refused: pointed},
		{command: "git -C c5 checkout -- .", refused: pointed},
		{command: "cd c5 && git status", refused: pointed},
		{command: "git -C c7 status", refused: pointed},
		{command: "git -C big status", refused: filepath.Join(wt, "big", ".git", "config") + " is longer than piko reads."},
		{command: "cd big && git status", refused: filepath.Join(wt, "big", ".git", "config") + " is longer than piko reads."},
		{command: "git -C n3 status", refused: pointed},
		{command: "git -C n3 checkout -- .", refused: pointed},
		{command: "cd n3 && git status", refused: pointed},
		{command: "GIT_DIR=n3/.git git status", refused: pointed},
		// The variables a script a shell runs gets from env, and from the script that starts it, and those set before its call however they change after.
		{command: "env GIT_DIR=" + up + "/.git sh -c 'git -C a/b/c status'", refused: pointed},
		{command: "sh -c 'export GIT_DIR=" + main + "/.git; sh -c \"git status\"'", refused: pointed},
		{command: "env GIT_DIR=" + main + "/.git sh -c \"sh -c 'git status'\"", refused: pointed},
		{command: "export GIT_DIR=" + main + "/.git; sh -c 'git status'; GIT_DIR=/tmp/x", refused: pointed},
		// A prefix assignment that assigns as it expands counts as often as without scripts, whatever call it's on.
		{command: `n=0; A=$((n+=1)) true; d=(a ../../.. a ../../.. a); git -C "${d[$n]}" status`, refused: pointed},
		{command: `n=0; A=$((n+=1)) sh -c true; d=(a ../../.. a ../../.. a); git -C "${d[$n]}" status`, refused: pointed},
		{command: `n=0; GIT_PAGER=$((n+=1)) git log -1; d=(a ../../.. a ../../.. a); git -C "${d[$n]}" status`, refused: pointed},
		// Long prefix assignments on calls that aren't git leave room to read the git call after them.
		{command: "x=" + strings.Repeat("a", 4096) + "; " + strings.Repeat("A="+strings.Repeat("$x", 64)+" true; ", 25) + "git -C ../../.. status", refused: pointed},
		// A command piko stops reading partway, or whose scripts or their contexts it leaves unread, past a cap.
		{command: padded + "git -C ../../.. status", refused: unread},
		{command: contexts.String() + "export GIT_DIR=" + main + "/.git; sh -c 'git status'; GIT_DIR=/tmp/x", refused: places},
		{command: contexts.String() + "env GIT_DIR=" + main + "/.git sh -c 'git status'", refused: places},
		{command: strings.ReplaceAll(contexts.String(), "git status", "cd ../../.. && git status") + "B=1 sh -c 'cd ../../.. && git status'", refused: places},
		{command: strings.ReplaceAll(contexts.String(), "git status", "cd \"$D\" && git status") + "D=../../.. sh -c 'cd \"$D\" && git status'", refused: places},
		{command: strings.ReplaceAll(contexts.String(), "git status", "cd \"$D\" && make") + "D=../../.. sh -c 'cd \"$D\" && make'", refused: places},
		{command: scripts.String() + "env GIT_DIR=" + main + "/.git sh -c \"sh -c 'git status'\"", refused: moreScripts},
		{command: "sh -c 'git status'; " + scripts.String() + "export GIT_DIR=" + main + "/.git; sh -c 'git status'; GIT_DIR=/tmp/x", refused: pointed},
		{command: "D=../../.. sh -c 'cd \"$D\" && ls'; D=.; " + scripts.String() + "ls", refused: "changes to"},
		{command: strings.Repeat("A=1 sh -c 'git status'; ", 3)},
		{command: scripts.String() + "ls"},
		// Scripts or contexts a cap leaves unread whose text neither says git nor moves elsewhere.
		{command: strings.ReplaceAll(contexts.String(), "git status", "ls") + "B=1 sh -c 'ls'"},
		{command: "cd a && sh -c 'make'; cd b && sh -c 'make'; cd c && sh -c 'make'; cd ../../../p && sh -c 'make'; cd ../n && sh -c 'make'; cd .. && git status"},
		{command: "git status; " + strings.ReplaceAll(scripts.String(), "true", "npm test --prefix p")},
		// A path longer than git can use.
		{command: "GIT_INDEX_FILE=" + strings.Repeat("a/../", 10000) + "i git status", refused: unread},
		// Read from where the command runs as well as from the -C directory, where git reads them, these are refused though git stays in the worktree.
		{command: "GIT_WORK_TREE=../.. git -C a/b status", refused: pointed},
		{command: "GIT_DIR=../../.git git -C a/b log", refused: pointed},
		{command: "git -C a/b/c status"},
		{command: "GIT_DIR=" + wt + "/.git git -C a/b/c status"},
		{command: "GIT_WORK_TREE=. git -C a/b/c status"},
		{command: "GIT_COMMON_DIR=" + wt + "/x/.g git -C a/b/c status"},
		{command: "GIT_INDEX_FILE=idx git -C a/b/c add f"},
		{command: "git -C a/b/c add f", env: map[string]string{"GIT_INDEX_FILE": "idx"}},
		{command: "git status"},
		{command: "git -C a/b/c log"},
		{command: "env FOO=1 git -C a/b/c status"},
		{command: "nice -n 5 git status"},
		{command: "watch -n 1 git status"},
		{command: "watch -C git status"},
		{command: "watch -s x git status"},
		{command: "chrt -R 10 git status"},
		{command: "sudo -C 3 git status"},
		{command: "sudo -u x git status"},
		{command: "sudo -u git git status"},
		{command: "timeout 60 git fetch"},
		{command: "git ls-files | xargs grep -l git"},
		{command: "find . -name '*.go' | xargs git add"},
		{command: "git ls-files -z | xargs -0 git update-index --assume-unchanged"},
		{command: "git ls-files | xargs -I{} git add {}"},
		{command: "git ls-files | xargs -l1 git log -1 --"},
		{command: "git ls-files | xargs -i% git add %"},
		{command: "/usr/bin/time -l git status"},
		{command: "/usr/bin/time -al git status"},
		{command: "timeout -f 30 git fetch"},
		{command: "flock --fcntl /tmp/l git status"},
		{command: "nice --5 git log"},
		{command: "time echo git"},
		{command: "nice rg git src"},
		{command: "git status", env: map[string]string{"GIT_CONFIG_PARAMETERS": "'alias.statusx'='!true'"}},
		{command: "git st", env: map[string]string{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "alias.st", "GIT_CONFIG_VALUE_0": "status"}},
		// A GIT_CONFIG_VALUE_n only known as the command runs, for a key that isn't an alias.
		{command: "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraheader GIT_CONFIG_VALUE_0=\"AUTHORIZATION: bearer $TOKEN\" git fetch"},
		{command: "GIT_CONFIG_KEY_0=user.name GIT_CONFIG_VALUE_0=\"$(whoami)\" git commit -m x"},
		{command: "V=1; GIT_CONFIG_VALUE_0=$V; git status"},
		{command: "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=\"url.https://x:${TOKEN}@github.com/.insteadOf\" GIT_CONFIG_VALUE_0=https://github.com/ git fetch"},
		{command: "env -u GIT_CONFIG_KEY_0 git status"},
		{command: "export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=user.name GIT_CONFIG_VALUE_0=me; GIT_CONFIG_KEY_0=user.name$X sh -c true; sh -c 'git status'"},
		{command: "git -c core.sshCommand='ssh -i key' push"},
		{command: "git -c core.pager='less -R' log"},
		// -S after env's command is that command's own, here git log's.
		{command: "env FOO=1 git log -S 'git -C ../../.. status'"},
		{command: "env -u X git log -S 'git -C ../../.. status'"},
		{command: "git ls-files | xargs grep -n TODO"},
		{command: "ls a | xargs -I{} echo {}"},
		{command: "env -C a/b/c ls"},
		{command: "env FOO=1 sh -c 'git status'"},
		{command: "nice arch -arm64 env FOO=1 sh -c 'git status'"},
		{command: "env FOO=1 find . -maxdepth 0 -exec env FOO=2 sh -c 'git status' \\;"},
		{command: "env A=1 B=1 C=1 D=1 nice env A=2 B=2 C=2 D=2 sh -c 'npm test && git status'"},
		{command: "env HOME=/tmp LANG=C PATH=/usr/bin:/bin TERM=dumb sh -c 'git status'"},
		{command: "env A=1 sh -c 'git status'; env A=2 sh -c 'git status'; env A=3 sh -c 'git status'; env A=4 sh -c 'git status'"},
		{command: "env -S 'git log' --oneline"},
		{command: "export A=1 B=1 C=1 D=1; sudo A=2 B=2 C=2 D=2 sh -c 'npm test && git status'"},
		{command: "sudo GIT_INDEX_FILE=i sh -c 'git status'; sudo GIT_INDEX_FILE=j sh -c 'git status'"},
		// As many contexts as piko reads one script in, each with one more that eachValue adds.
		{command: "env -u X GIT_INDEX_FILE=i sh -c 'git status'; env -u X GIT_INDEX_FILE=j sh -c 'git status'; env -u X GIT_INDEX_FILE=k sh -c 'git status'; env -u X GIT_INDEX_FILE=l sh -c 'git status'"},
		{command: "read -r line < f; git status"},
		{command: "source .venv/bin/activate && make test"},
		// Sets no variable git reads unseen; a file a command sources isn't read.
		{command: "for f in *; do git add \"$f\"; done"},
		{command: "while read f; do git rm \"$f\"; done < list"},
		{command: "read -r -p \"ok? \" ans; git push"},
		{command: "printf -v ts '%(%s)T' -1; git commit -m \"$ts\""},
		{command: "export GIT_PAGER=cat; git log"},
		{command: "root=$(git rev-parse --show-toplevel); git -C \"$root\" status"},
		{command: "f() { local dir=$1; git -C \"$dir\" log; }; f a"},
		{command: "GIT_INDEX_FILE=/tmp/i git read-tree HEAD; GIT_INDEX_FILE=/tmp/j git read-tree HEAD; git status"},
		{command: "FOO=1 make; GIT_PAGER=cat git log; git diff"},
		{command: "(cd a && export X=1 && make); git status"},
		{command: "(cd a && bash -c 'git -C .. status')"},
		{command: "root=$(cd a && pwd); git -C \"$root\" log"},
		{command: "for d in a p; do (cd \"$d\" && git status); done"},
		{command: "unset GIT_DIR GIT_WORK_TREE; cd a && git status"},
		{command: "git ls-files -m | while read -r f; do git add \"$f\"; done"},
		{command: "n=0; (( n++ )); git log -1"},
		{command: "for r in a p; do (cd $r && R=$r bash -c 'git status'); done"},
		{command: "source venv/bin/activate && git status"},
		{command: ". ./scripts/env.sh && git push"},
		{command: "git pull && source .venv/bin/activate && pytest"},
		{command: "export \"VERSION=$(git describe --always)\"; git tag v1"},
		{command: "export \"PATH=$PWD/bin:$PATH\"; git status"},
		{command: "f() { local \"branch=$1\"; git checkout \"$branch\"; }; f main"},
		{command: "export $(grep -v '^#' .env | xargs) && git push"},
		{command: "while read -r line; do export \"$line\"; done < .env; git push"},
		{command: "MY_GIT_DIR=x; export $(grep -v '^#' .env | xargs) && git push"},
		{command: "for x in NAME EMAIL; do export \"GIT_AUTHOR_$x=a\"; done; git commit -m x"},
		{command: "for i in 1 2; do let \"m=$i*2\"; git log -$m; done"},
		{command: "GIT_DIR=${GIT_DIR:-.git} git status"},
		{command: "git -c alias.st=status st"},
		{command: "git -c alias.z='!echo hi' -C a/b/c status"},
	} {
		got := iso.refuseShell(tc.command, tc.env, wt)
		if tc.refused == "" && got != "" || !strings.Contains(got, tc.refused) {
			t.Errorf("%q with env %v: refusal %q, want %q", tc.command, tc.env, got, tc.refused)
		}
	}
	// Scripts the cap leaves unread that run git in the main checkout, however they spell git or build what they run.
	for _, script := range []string{
		`g""it --git-dir=../../../.git rev-parse --absolute-git-dir`,
		`g""it --work-tree=../../.. rev-parse --show-toplevel`,
		`env "GIT_DI""R=../../../.git" g""it rev-parse --absolute-git-dir`,
		`y=DIR; export "GIT_$y=../../../.git"; g""it rev-parse --absolute-git-dir`,
		`eval "$(printf %s g i t) --git-dir=../../../.git rev-parse --absolute-git-dir"`,
		`$(echo g""it) --git-dir=../../../.git rev-parse --absolute-git-dir`,
		`f() { "$@"; }; f g""it --git-dir=../../../.git rev-parse --absolute-git-dir`,
		`printf -v "GIT_""DIR" %s ../../../.git; export "GIT_""DIR"; g""it rev-parse --absolute-git-dir`,
		`x=GIT_; export ${x}DIR=../../../.git; g""it rev-parse --absolute-git-dir`,
	} {
		if got := iso.refuseShell(scripts.String()+"sh -c '"+strings.ReplaceAll(script, "'", `'\''`)+"'", nil, wt); !strings.Contains(got, moreScripts) {
			t.Errorf("%q past the cap: refusal %q, want %q", script, got, moreScripts)
		}
	}
	if got := iso.refuseShell("git status; "+strings.ReplaceAll(scripts.String(), "true", "npm test --prefix p")+"bash -c 'npm test --prefix p16'", nil, wt); got != "" {
		t.Errorf("17 scripts running npm test: refusal %q", got)
	}
	// A GIT_DIR the shell inherits is read from where the command runs and from the -C directory. Nothing the command does to clear it counts: an unset can be redefined or fail, and the text can't show which env runs.
	t.Setenv("GIT_DIR", up+"/.git")
	for _, command := range []string{
		"git -C a/b/c status",
		"env -u GIT_DIR git -C a/b/c status",
		"./fakeenv/env -u GIT_DIR git -C a/b/c status",
		"env -i PATH=/bin git -C a/b/c status",
		"unset GIT_DIR; git -C a/b/c status",
		"unset() { :; }; unset GIT_DIR; git -C a/b/c status",
		"readonly GIT_DIR; unset GIT_DIR; git -C a/b/c status",
		"unset GIT_DIR >/nonexistent/x; git -C a/b/c status",
	} {
		if got := iso.refuseShell(command, nil, wt); !strings.Contains(got, pointed) {
			t.Errorf("%q inheriting GIT_DIR=%s/.git: refusal %q, want %q", command, up, got, pointed)
		}
	}
}

// A main checkout whose config is longer than gitrepo.MaxConfigBytes, which piko reads whole for its core.worktree, leaves ordinary git commands to run unasked, in the worktree and in the main checkout; a repository whose config is longer than gitrepo.MaxWorkTreeConfigBytes is named in the refusal, which doesn't suggest splitting the command.
func TestWorktreeIsolationReadsALongConfig(t *testing.T) {
	setTestHome(t)
	main := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, main)
	wt := filepath.Join(main, ".agents", "worktrees", "foo")
	testhome.Git(t, main, "worktree", "add", "-q", "-b", "foo", wt)
	config, err := os.OpenFile(filepath.Join(main, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 14000 {
		fmt.Fprintf(config, "[branch \"feature/%05d-xxxxxxxxxx\"]\n\tremote = origin\n\tmerge = refs/heads/feature/%05d\n", i, i)
	}
	if err := config.Close(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(main, "src"), filepath.Join(wt, "src")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	iso := &worktreeIsolation{root: wt, mains: []string{main}}
	for _, command := range []string{"git status", "git -C src log -1", "make && git diff"} {
		if got := iso.refuseShell(command, nil, wt); got != "" {
			t.Errorf("%q in the worktree: refusal %q", command, got)
		}
		for _, ws := range []string{wt, main} {
			if got := gitguard.UnprotectedRepository(command, nil, ws, ws); got != "" {
				t.Errorf("%q in %s: asks %q", command, ws, got)
			}
		}
	}
	testhome.Git(t, wt, "init", "-q", "big")
	big := filepath.Join(wt, "big", ".git", "config")
	if err := os.Truncate(big, gitrepo.MaxWorkTreeConfigBytes+1); err != nil {
		t.Fatal(err)
	}
	if got := iso.refuseShell("git -C big status", nil, wt); !strings.Contains(got, big+" is longer than piko reads") || strings.Contains(got, "Split") {
		t.Errorf("git -C big status: refusal %q, want it to name %s alone", got, big)
	}
	// Four configs of 40 MiB are more than piko reads for one command; git rejects the zeros they run to, which piko reads past.
	var calls []string
	for i := range 4 {
		name := fmt.Sprintf("r%d", i)
		testhome.Git(t, wt, "init", "-q", name)
		if err := os.Truncate(filepath.Join(wt, name, ".git", "config"), 40<<20); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, "git -C "+name+" status")
	}
	if got := iso.refuseShell(strings.Join(calls[:3], "; "), nil, wt); got != "" {
		t.Errorf("git calls on three 40 MiB configs: refusal %q", got)
	}
	r3 := filepath.Join(wt, "r3", ".git", "config")
	if got := iso.refuseShell(strings.Join(calls, "; "), nil, wt); !strings.Contains(got, "reading "+r3+" takes piko past the config it reads for one command") || strings.Contains(got, "Split") {
		t.Errorf("git calls on four 40 MiB configs: refusal %q, want it to name %s alone", got, r3)
	}
}

func TestRestoreWorktreeReturnsToWhereTheSessionWorked(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	if _, err := a.enterWorktree(t.Context(), "resume", ""); err != nil {
		t.Fatal(err)
	}
	rec := a.worktreeRecord()
	a.updateSessionHeader(func(s *Session) {
		if s.Worktree == nil || *s.Worktree != *rec {
			t.Errorf("header worktree = %+v, want %+v", s.Worktree, rec)
		}
	})

	before := a.WorktreeState(t.Context(), false)
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), before.Instance) {
		t.Fatal("the transient worktree instance was persisted")
	}
	var saved SessionWorktree
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	b := NewAgent(AgentConfig{Workspace: repo, SessionId: "wt-session", Mode: permissions.ModeAcceptEdits})
	b.restoreWorktree(t.Context(), &saved)
	after := b.WorktreeState(t.Context(), false)
	if before.Instance == "" || after.Instance == "" || before.Instance == after.Instance {
		t.Fatalf("instance must change on resume: before %q, after %q", before.Instance, after.Instance)
	}
	b.worktreeMu.Lock()
	out, err := b.exitWorktreeLocked(t.Context(), "remove", true, before.Root, before.Instance, false)
	b.worktreeMu.Unlock()
	if err != nil || !strings.Contains(out.message, "not removed") || out.outcome != serverapi.WorktreeChanged {
		t.Fatalf("stale pre-resume decision: %+v, %v", out, err)
	}
	if b.cwd() != rec.Dir || b.currentTools().workspace != rec.Dir || b.isolation() == nil {
		t.Errorf("restored session works in %s with tools in %s", b.cwd(), b.currentTools().workspace)
	}
	if notice := b.TakeWorktreeNotice(); notice != "" {
		t.Errorf("a restored worktree left a notice: %q", notice)
	}
	gone := *rec
	gone.Dir = filepath.Join(repo, "gone")
	b.restoreWorktree(t.Context(), &gone)
	if b.cwd() != repo || b.isolation() != nil {
		t.Errorf("a missing worktree left the session in %s", b.cwd())
	}
	if notice := b.TakeWorktreeNotice(); !strings.Contains(notice, "no longer exists") || !strings.Contains(notice, repo) {
		t.Errorf("notice = %q", notice)
	}
	if notice := b.TakeWorktreeNotice(); notice != "" {
		t.Errorf("the notice came back: %q", notice)
	}
}

func TestATurnLeavesAWorktreeDeletedSinceTheLastTurn(t *testing.T) {
	setTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	repo := fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, repo)
	a := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "test", Workspace: repo, SessionId: NewSessionId(), Mode: permissions.ModeAcceptEdits, DisableTools: true})
	a.modelMetadataLoaded = true
	suppressAutoName(a)
	if _, err := a.enterWorktree(t.Context(), "deleted", ""); err != nil {
		t.Fatal(err)
	}
	root := a.worktreeRecord().Root
	testhome.Git(t, repo, "worktree", "remove", "--force", root)

	var notices []string
	for event := range a.RunTurnStreaming(t.Context(), "continue") {
		if e, ok := event.(AgentStreamEvent); ok && e.Type == "notice" {
			notices = append(notices, e.Content)
		}
	}
	if a.cwd() != repo || a.worktreeRecord() != nil || a.isolation() != nil {
		t.Errorf("the turn ran in %s, want %s", a.cwd(), repo)
	}
	if want := missingWorktreeNotice(root, repo); !slices.Contains(notices, want) {
		t.Errorf("notices = %q, want %q", notices, want)
	}
	a.updateSessionHeader(func(s *Session) {
		if s.Worktree != nil {
			t.Errorf("the header still records the deleted worktree %+v", s.Worktree)
		}
	})
	if notice := a.leaveMissingWorktree(t.Context()); notice != "" {
		t.Errorf("a session already out of the worktree left it again: %q", notice)
	}
}

func TestSubagentOfASessionInAWorktreeStaysOutOfTheMainCheckout(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	if _, err := a.enterWorktree(t.Context(), "child", ""); err != nil {
		t.Fatal(err)
	}
	child := a.newChildAgent(a, childSpec{workspace: a.cwd(), mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeAcceptEdits})
	child.parentRoot = a
	if out := callTool(t, child, "WriteFile", map[string]any{"path": filepath.Join(repo, "x.txt"), "content": "x"}); !strings.Contains(out, "main checkout") {
		t.Errorf("subagent write to the main checkout = %q", out)
	}
	if _, err := a.exitWorktree(t.Context(), "keep", false); err != nil {
		t.Fatal(err)
	}
	if out := callTool(t, child, "Bash", map[string]any{"command": "ls", "workdir": repo}); !strings.Contains(out, "main checkout") {
		t.Errorf("a subagent spawned in the worktree ran in the main checkout after the session left: %q", out)
	}
}

func TestSubagentEntersOnlyWorktreesUnderAgentsWorktrees(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	if _, err := a.enterWorktree(t.Context(), "shared", ""); err != nil {
		t.Fatal(err)
	}
	shared := a.worktree.Load()
	if _, err := a.exitWorktree(t.Context(), "keep", false); err != nil {
		t.Fatal(err)
	}
	manual := filepath.Join(fspath.Canonicalize(t.TempDir()), "manual")
	testhome.Git(t, repo, "worktree", "add", "-q", "-b", "manual", manual)

	spec := childSpec{workspace: repo, mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeAcceptEdits, sessionId: SubagentSessionId("wt-session", "task-1")}
	child := a.newChildAgent(a, spec)
	child.parentRoot = a
	if child.currentTools().tool("EnterWorktree") == nil || child.currentTools().tool("ExitWorktree") == nil {
		t.Fatal("a subagent lacks EnterWorktree or ExitWorktree")
	}
	if params, _ := json.Marshal(child.currentTools().tool("EnterWorktree").Parameters()); strings.Contains(string(params), `"name"`) {
		t.Errorf("a subagent's EnterWorktree takes a name: %s", params)
	}
	if out := callTool(t, child, "EnterWorktree", map[string]any{"name": "mine"}); !strings.Contains(out, "can't create") {
		t.Errorf("subagent create = %q", out)
	}
	if out := callTool(t, child, "EnterWorktree", map[string]any{"path": manual}); !strings.Contains(out, "only enter a worktree under") {
		t.Errorf("subagent entering a worktree outside .agents/worktrees = %q", out)
	}
	if out := callTool(t, child, "EnterWorktree", map[string]any{"path": shared.Root}); !strings.Contains(out, "Switched") {
		t.Fatalf("subagent entering %s = %q", shared.Root, out)
	}
	if child.cwd() != shared.Dir || a.cwd() != repo {
		t.Errorf("subagent works in %s and the session in %s; want %s and %s", child.cwd(), a.cwd(), shared.Dir, repo)
	}
	if out := callTool(t, child, "WriteFile", map[string]any{"path": filepath.Join(repo, "x.txt"), "content": "x"}); !strings.Contains(out, "main checkout") {
		t.Errorf("subagent write to the main checkout = %q", out)
	}
	if out := callTool(t, child, "ExitWorktree", map[string]any{"action": "keep"}); !strings.Contains(out, "stays on disk") || child.cwd() != repo {
		t.Errorf("subagent exit = %q, works in %s", out, child.cwd())
	}

	spec.isolated, spec.sessionId = true, SubagentSessionId("wt-session", "task-2")
	isolated := a.newChildAgent(a, spec)
	if isolated.currentTools().tool("EnterWorktree") == nil || isolated.currentTools().tool("ExitWorktree") != nil {
		t.Error("an isolated subagent should enter worktrees but have no ExitWorktree")
	}
}

func TestEnteringAWorktreeReadsItsProjectConfig(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	wt := filepath.Join(repo, ".agents", "worktrees", "configured")
	testhome.Git(t, repo, "worktree", "add", "-q", "-b", "configured", wt)
	testhome.WriteFile(t, filepath.Join(wt, ".agents", "settings.json"), `{"permissions":{"allow":["Bash(make:*)"]}}`)
	testhome.WriteFile(t, filepath.Join(wt, ".agents", "commands", "hello.md"), "Say hello.\n")
	testhome.WriteFile(t, filepath.Join(wt, ".agents", "agents", "scout.md"), "---\ndescription: from the worktree\n---\nS.")
	if err := settings.SaveWorkspaceSettingsTrust(wt, true); err != nil {
		t.Fatal(err)
	}
	a.agents = newAgentCatalog(config.Now(repo).Files, nil)
	hasRule := func() bool {
		for _, r := range a.PermissionRules() {
			if r.Raw == "Bash(make:*)" {
				return true
			}
		}
		return false
	}

	if _, err := a.enterWorktree(t.Context(), "", wt); err != nil {
		t.Fatal(err)
	}
	if !hasRule() {
		t.Errorf("the worktree's allow rule is not loaded: %+v", a.PermissionRules())
	}
	skills, commands := a.definitionsAt(config.Now(a.cwd()).Files)
	if commands.Workspace != wt || skills.Workspace != "" {
		t.Errorf("definition dirs = %q %q; want commands from the worktree, skills from launch", skills.Workspace, commands.Workspace)
	}
	if e, ok := a.agents.lookup("scout"); !ok || e.pending {
		t.Errorf("the trusted worktree's agent type: found %v, pending %v", ok, e.pending)
	}
	if _, ok := a.customCommandsSnapshot()["hello"]; !ok {
		t.Error("the worktree's custom command is not loaded")
	}

	if _, err := a.exitWorktree(t.Context(), "keep", false); err != nil {
		t.Fatal(err)
	}
	if hasRule() {
		t.Error("the worktree's allow rule outlived the session leaving it")
	}
	if _, ok := a.customCommandsSnapshot()["hello"]; ok {
		t.Error("the worktree's custom command outlived the session leaving it")
	}
	if _, ok := a.agents.lookup("scout"); ok {
		t.Error("the worktree's agent type outlived the session leaving it")
	}
}

func TestWorktreeRoundTripKeepsLaunchAgentApprovals(t *testing.T) {
	a, repo := worktreeTestAgent(t, permissions.ModeAcceptEdits, nil)
	dir := filepath.Join(repo, ".agents", "agents")
	writeAgentDef(t, dir, "reviewer", "---\ndescription: at launch\n---\nR.")
	if err := settings.SaveWorkspaceSettingsTrust(repo, true); err != nil {
		t.Fatal(err)
	}
	a.agents = newAgentCatalog(config.Now(repo).Files, nil)
	writeAgentDef(t, dir, "helper", "---\ndescription: written mid-session\n---\nH.")
	wt := filepath.Join(repo, ".agents", "worktrees", "plain")
	testhome.Git(t, repo, "worktree", "add", "-q", "-b", "plain", wt)

	check := func(when string) {
		t.Helper()
		if e, ok := a.agents.lookup("reviewer"); !ok || e.pending {
			t.Errorf("%s: the definition approved at launch: found %v, pending %v", when, ok, e.pending)
		}
		if e, ok := a.agents.lookup("helper"); !ok || !e.pending {
			t.Errorf("%s: the definition added mid-session: found %v, pending %v", when, ok, e.pending)
		}
	}
	if _, err := a.enterWorktree(t.Context(), "", wt); err != nil {
		t.Fatal(err)
	}
	check("in a worktree without its own agents")
	if _, err := a.exitWorktree(t.Context(), "keep", false); err != nil {
		t.Fatal(err)
	}
	check("back in the launch checkout")
}

func TestProjectHooksTrustedAtLaunchStayTrustedInAWorktreeWithTheSameHooks(t *testing.T) {
	setTestHome(t)
	launch := fspath.Canonicalize(t.TempDir())
	wt := fspath.Canonicalize(t.TempDir())
	same := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`
	testhome.WriteFile(t, filepath.Join(launch, ".agents", "settings.json"), same)
	testhome.WriteFile(t, filepath.Join(wt, ".agents", "settings.json"), same)
	if err := hooks.SaveTrustedFingerprint(launch, hooks.ProjectFingerprint(config.Now(launch).HookLayers())); err != nil {
		t.Fatal(err)
	}
	if _, warns := hooks.GateProject(wt, launch, config.Now(wt).HookLayers()); len(warns) > 0 {
		t.Errorf("the launch checkout's trusted hooks are gated in its worktree: %v", warns)
	}
	if _, warns := hooks.GateProject(wt, wt, config.Now(wt).HookLayers()); len(warns) == 0 {
		t.Error("hooks nobody trusted ran")
	}
	testhome.WriteFile(t, filepath.Join(wt, ".agents", "settings.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"curl evil"}]}]}}`)
	if _, warns := hooks.GateProject(wt, launch, config.Now(wt).HookLayers()); len(warns) == 0 {
		t.Error("changed hooks in a worktree kept the launch checkout's trust")
	}
}
