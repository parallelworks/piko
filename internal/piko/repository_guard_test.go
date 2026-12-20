package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
)

// makeGitDir lays out what git takes for a repository: a HEAD naming a branch, beside objects and refs.
func makeGitDir(t *testing.T, dir string) {
	t.Helper()
	for _, sub := range []string{"objects", filepath.Join("refs", "heads")} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeGitFile(t *testing.T, dir, gitDir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// plantedWorkspace is a repository holding a folder shaped like a bare repository, a .git file leading to another, a plain folder and a submodule.
func plantedWorkspace(t *testing.T) string {
	t.Helper()
	ws := fspath.Canonicalize(t.TempDir())
	makeGitDir(t, filepath.Join(ws, ".git"))
	makeGitDir(t, filepath.Join(ws, "bare"))
	makeGitDir(t, filepath.Join(ws, "evil"))
	writeGitFile(t, filepath.Join(ws, "sub"), "../evil")
	makeGitDir(t, filepath.Join(ws, ".git", "modules", "mod"))
	writeGitFile(t, filepath.Join(ws, "mod"), "../.git/modules/mod")
	if err := os.Mkdir(filepath.Join(ws, "plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestGitAsksAboutARepositoryPwCodeDoesntProtect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reads commands as bash")
	}
	ws := plantedWorkspace(t)
	bare := filepath.Join(ws, "bare") + " is shaped like a bare repository"
	leads := filepath.Join(ws, "sub", ".git") + " leads to " + filepath.Join(ws, "evil") + ", outside any .git directory"
	pointed := "it points git at " + filepath.Join(ws, "evil") + ", outside any .git directory"
	unknown := "it runs from a directory piko can't read before it runs"
	for _, c := range []struct{ command, workdir, want string }{
		{"git log", "", ""},
		{"git status", "plain", ""},
		{"cd plain && git log", "", ""},
		{"cd mod && git status", "", ""},
		{"cd .git && git log", "", ""},
		{"git --git-dir=.git/modules/mod log", "", ""},
		{"cat .gitignore && ls", "", ""},
		{"cd bare && git log", "", bare},
		{"git log", "bare", bare},
		{"cd bare/objects && git log", "", bare},
		{"(cd bare && git log); git status", "", bare},
		{"pushd sub && git status", "", leads},
		{"git -C sub status", "", leads},
		{"git --git-dir=evil log", "", pointed},
		{"GIT_DIR=evil git log", "", pointed},
		{"env GIT_DIR=evil git log", "", pointed},
		{`cd "$(echo bare)" && git log`, "", unknown},
		{"ls | xargs -I{} git -C {} status", "", unknown},
		{"env -C bare git log", "", unknown},
	} {
		workdir := filepath.Join(ws, c.workdir)
		got := unprotectedRepository(c.command, nil, ws, workdir)
		if c.want == "" && got != "" || c.want != "" && got != unprotectedRepositoryReason+": "+c.want {
			t.Errorf("%s (workdir %q) = %q, want %q", c.command, c.workdir, got, c.want)
		}
	}
}

// gitDirectory takes a folder for a repository wherever git does, as in shapes a plain clone can deliver; checked against git 2.55.
func TestGitDirectoryReadsLikeGit(t *testing.T) {
	root := t.TempDir()
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	mkdirs := func(paths ...string) {
		t.Helper()
		for _, p := range paths {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	at := func(name string) string { return filepath.Join(root, name) }

	write(at("files/HEAD"), "ref: refs/heads/main\n", 0o644)
	write(at("files/objects"), "", 0o755)
	write(at("files/refs"), "", 0o755)

	write(at("commondir/HEAD"), "ref: refs/heads/main\n", 0o644)
	write(at("commondir/commondir"), "../common\n", 0o644)
	mkdirs(at("common/objects"), at("common/refs"))

	write(at("detached/HEAD"), "ABCDEF0123456789ABCDEF0123456789ABCDEF01 trailing\n", 0o644)
	mkdirs(at("detached/objects"), at("detached/refs"))

	write(at("refhead"), "ref: refs/heads/main\n", 0o644)
	mkdirs(at("linked/objects"), at("linked/refs"))
	if err := os.Symlink("../refhead", at("linked/HEAD")); err != nil {
		t.Fatal(err)
	}

	// .git/logs has a HEAD starting with an object name and a refs folder, but no objects.
	write(at("logs/HEAD"), strings.Repeat("0", 40)+" "+strings.Repeat("a", 40)+" me 0 +0000\tclone\n", 0o644)
	mkdirs(at("logs/refs"))

	for dir, want := range map[string]bool{"files": true, "commondir": true, "detached": true, "linked": false, "logs": false, "common": false} {
		if got := gitDirectory(at(dir)); got != want {
			t.Errorf("gitDirectory(%s) = %v, want %v", dir, got, want)
		}
	}
}

// Ways past the guard the review found: a bare repository in .aws, git past the directories piko reads, --git-dir or GIT_DIR read after -C, GIT_DIR and GIT_COMMON_DIR in the Bash tool's env, and git spelled with quotes.
func TestGitGuardFollowsGitWherePwCodeLostIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reads commands as bash")
	}
	ws := plantedWorkspace(t)
	makeGitDir(t, filepath.Join(ws, ".aws", "evil"))
	evil := filepath.Join(ws, "evil")
	pointed := unprotectedRepositoryReason + ": it points git at " + evil + ", outside any .git directory"
	common := unprotectedRepositoryReason + ": it points git's common directory, which holds its config, at " + evil + ", outside any .git directory"
	bare := unprotectedRepositoryReason + ": " + filepath.Join(ws, "bare") + " is shaped like a bare repository"
	for _, c := range []struct {
		command string
		env     map[string]string
		want    string
	}{
		{"cd .aws/evil && git status", nil, unprotectedRepositoryReason + ": " + filepath.Join(ws, ".aws", "evil") + " is shaped like a bare repository"},
		{"git --git-dir=.aws/evil log", nil, unprotectedRepositoryReason + ": it points git at " + filepath.Join(ws, ".aws", "evil") + ", outside any .git directory"},
		{"cd d/a; cd ../b; cd ../c; cd ../d; cd ../e; cd ../f; cd ../g; cd ../../bare && git status", nil, unprotectedRepositoryReason + ": it runs from a directory piko can't read before it runs"},
		{"git --git-dir=../evil -C sub log", nil, pointed},
		{"GIT_DIR=../evil git -C sub log", nil, pointed},
		{"git log", map[string]string{"GIT_DIR": "evil"}, pointed},
		{"git status", map[string]string{"GIT_COMMON_DIR": "evil"}, common},
		{"GIT_COMMON_DIR=evil git status", nil, common},
		{"cd bare && g''it status", nil, bare},
		{`"g"it -C bare status`, nil, bare},
		{"git log", map[string]string{"GIT_DIR": ".git"}, ""},
	} {
		if got := unprotectedRepository(c.command, c.env, ws, ws); got != c.want {
			t.Errorf("%s (env %v) = %q, want %q", c.command, c.env, got, c.want)
		}
	}

	// A workspace that is a worktree of its own .bare can't vouch for a .bare a clone brought along: git reads a relative --git-dir or GIT_DIR after -C.
	layout := fspath.Canonicalize(t.TempDir())
	makeGitDir(t, filepath.Join(layout, ".bare"))
	writeGitFile(t, layout, "./.bare")
	makeGitDir(t, filepath.Join(layout, "vendor", "x", ".bare"))
	cloned := unprotectedRepositoryReason + ": it points git at " + filepath.Join(layout, "vendor", "x", ".bare") + ", outside any .git directory"
	for _, command := range []string{"git --git-dir=.bare -C vendor/x status", "GIT_DIR=.bare git -C vendor/x status"} {
		if got := unprotectedRepository(command, nil, layout, layout); got != cloned {
			t.Errorf("%s = %q, want %q", command, got, cloned)
		}
	}
	if got := unprotectedRepository("git --git-dir=.bare status", nil, layout, layout); got != "" {
		t.Errorf("the workspace's own .bare = %q, want nothing to confirm", got)
	}
}

// A workspace that is a worktree of a bare repository, as with a .bare folder beside it, keeps it as its own.
func TestGitTrustsTheWorkspacesOwnBareRepository(t *testing.T) {
	ws := fspath.Canonicalize(t.TempDir())
	makeGitDir(t, filepath.Join(ws, ".bare"))
	writeGitFile(t, ws, "./.bare")
	if got := unprotectedRepository("git log", nil, ws, ws); got != "" {
		t.Errorf("the workspace's own repository = %q, want nothing to confirm", got)
	}
	other := fspath.Canonicalize(t.TempDir())
	makeGitDir(t, filepath.Join(other, ".bare"))
	writeGitFile(t, other, "./.bare")
	if got := unprotectedRepository("cd "+other+" && git log", nil, ws, ws); !strings.HasPrefix(got, unprotectedRepositoryReason) {
		t.Errorf("another checkout's .bare = %q, want it confirmed", got)
	}
}

// No allow rule lifts the confirmation, and plan mode asks about an inspection it would otherwise run.
func TestBashConfirmsGitOnAnUnprotectedRepository(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reads commands as bash")
	}
	setTestHome(t)
	ws := plantedWorkspace(t)
	for _, engine := range []*permissions.Engine{
		permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"Bash(git status)"})),
		permissions.NewEngine(permissions.ModePlan, nil),
	} {
		var reasons []string
		tool := &BashTool{
			workspace: ws,
			engine:    engine,
			ConfirmDangerous: func(_ context.Context, _, _, reason string) ConfirmResult {
				reasons = append(reasons, reason)
				return ConfirmResult{}
			},
		}
		raw, _ := json.Marshal(bashArgs{Command: "git status", Workdir: "bare"})
		_, err := tool.Execute(t.Context(), raw)
		declined(t, err)
		if len(reasons) != 1 || !strings.HasPrefix(reasons[0], unprotectedRepositoryReason) {
			t.Errorf("%s: reasons %q, want the unprotected repository", engine.Mode(), reasons)
		}
		reasons = nil
		raw, _ = json.Marshal(bashArgs{Command: "git status"})
		if _, err := tool.Execute(t.Context(), raw); err != nil || len(reasons) != 0 {
			t.Errorf("%s: git in the workspace's own repository asked %q, %v", engine.Mode(), reasons, err)
		}
	}

	bypass := permissions.NewEngine(permissions.ModeBypass, nil)
	if got := unprotectedRepositoryUse(bypass, "git status", nil, ws, filepath.Join(ws, "bare")); got != "" {
		t.Errorf("a local bypass, the user's standing yes, confirmed %q", got)
	}
	bypass.SetRemoteTurn(true)
	if got := unprotectedRepositoryUse(bypass, "git status", nil, ws, filepath.Join(ws, "bare")); got == "" {
		t.Error("a remote bypass turn didn't confirm")
	}
	bypass.SetRemoteCeiling(permissions.ModeBypass)
	if got := unprotectedRepositoryUse(bypass, "git status", nil, ws, filepath.Join(ws, "bare")); got != "" {
		t.Errorf("a remote bypass turn under a bypass ceiling confirmed %q", got)
	}

	// The Bash tool's env reaches the guard.
	remote := permissions.NewEngine(permissions.ModeBypass, nil)
	remote.SetRemoteTurn(true)
	var reasons []string
	tool := &BashTool{
		workspace: ws,
		engine:    remote,
		ConfirmDangerous: func(_ context.Context, _, _, reason string) ConfirmResult {
			reasons = append(reasons, reason)
			return ConfirmResult{}
		},
	}
	raw, _ := json.Marshal(bashArgs{Command: "git log", Env: map[string]string{"GIT_DIR": "evil"}})
	_, err := tool.Execute(t.Context(), raw)
	declined(t, err)
	if len(reasons) != 1 || !strings.HasPrefix(reasons[0], unprotectedRepositoryReason) {
		t.Errorf("a remote bypass turn with GIT_DIR in env: reasons %q, want the unprotected repository", reasons)
	}
}

// cd bare && git status is an inspection plan mode runs unasked, and git runs the fsmonitor a planted repository's config names.
func TestAPlantedRepositorysConfigNeverRunsUnasked(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git and bash")
	}
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	bare := filepath.Join(ws, "bare")
	makeGitDir(t, bare)
	marker := filepath.Join(ws, "ran")
	config := fmt.Sprintf("[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tworktree = %s\n\tfsmonitor = \"touch %s; false\"\n", bare, marker)
	if err := os.WriteFile(filepath.Join(bare, "config"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := &BashTool{
		workspace:        ws,
		engine:           permissions.NewEngine(permissions.ModePlan, nil),
		ConfirmDangerous: func(context.Context, string, string, string) ConfirmResult { return ConfirmResult{} },
	}
	raw, _ := json.Marshal(bashArgs{Command: "cd bare && git status"})
	_, err := tool.Execute(t.Context(), raw)
	declined(t, err)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the planted fsmonitor ran: %v", err)
	}
}

func TestSkillShellSkipsGitOnAnUnprotectedRepository(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reads commands as bash")
	}
	ws := plantedWorkspace(t)
	verdict, reason := checkShellCommand(permissions.NewEngine(permissions.ModeAcceptEdits, nil), "cd bare && git status", ws, false, permissions.ModeAcceptEdits, false, nil)
	if verdict != shellConfig || !strings.HasPrefix(reason, unprotectedRepositoryReason) {
		t.Errorf("verdict %v, %q, want the unprotected repository refused", verdict, reason)
	}
}

func TestAutoModeReviewsGitOnAnUnprotectedRepository(t *testing.T) {
	env := newAutoReviewEnv(t, permissions.ModeAuto, `{"outcome":"deny","rationale":"planted"}`, sseBashCall("cd bare && git status"), sseText("done"))
	makeGitDir(t, filepath.Join(env.ws, "bare"))
	if _, err := env.agent.RunTurn(t.Context(), "check the status"); err != nil {
		t.Fatal(err)
	}
	if len(env.reviews) != 1 || env.confirms != 0 {
		t.Fatalf("reviews = %d, confirms = %d, want 1 and 0", len(env.reviews), env.confirms)
	}
	if !strings.Contains(env.reviews[0], unprotectedRepositoryReason) {
		t.Error("the reviewer isn't told git would use an unprotected repository")
	}
}
