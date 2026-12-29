package gitguard

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/testhome"
)

// The guard asks about git a command runs after setting a variable git reads to find its repository in a way its text doesn't spell out, and reads a file the command sources no more than it did.
func TestGitAsksWhenTheCommandSetsWhatGitReadsUnseen(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and reads commands as bash")
	}
	ws := fspath.Canonicalize(t.TempDir())
	testhome.RepoAt(t, ws)
	testhome.WriteFile(t, filepath.Join(ws, ".venv", "bin", "activate"), "export GIT_DIR=elsewhere/.git\n")
	for command, asks := range map[string]bool{
		"read GIT_DIR < f; export GIT_DIR; git status": true,
		"(( GIT_DIR = 5 )); git status":                true,
		"v=GIT_DIR; let \"$v=5\"; git status":          true,
		"d=$(cat f); GIT_DIR=$d git status":            true,
		"d=x/.git; d=.git true; GIT_DIR=$d git status": true,
		"GIT_INDEX_FILE=/tmp/i git add f; git status":  false,
		"GIT_INDEX_FILE=$(mktemp) git add f":           true,
		"GIT_DIR=${GIT_DIR:-.git} git status":          false,
		"export \"V=$(git describe)\"; git tag v1":     false,
		"read -r line < f; git status":                 false,
		"source .venv/bin/activate && git status":      false,
	} {
		if got := UnprotectedRepository(command, nil, ws, ws); (got != "") != asks {
			t.Errorf("%s = %q, want asked=%v", command, got, asks)
		}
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

// The workspace's own repository is the user's, so one whose config is longer than gitrepo.MaxConfigBytes, which piko reads whole for its core.worktree, raises no question. One whose config is longer than gitrepo.MaxWorkTreeConfigBytes, which could set a working tree piko doesn't read, is asked about by name.
func TestLongWorkspaceConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	ws := fspath.Canonicalize(t.TempDir())
	testhome.RepoAt(t, ws)
	config, err := os.OpenFile(filepath.Join(ws, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 14000 {
		fmt.Fprintf(config, "[branch \"feature/%05d-xxxxxxxxxx\"]\n\tremote = origin\n\tmerge = refs/heads/feature/%05d\n", i, i)
	}
	if err := config.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	commands := []string{"git status", "git -C src log -1", "make && git diff"}
	for _, command := range commands {
		if got := UnprotectedRepository(command, nil, ws, ws); got != "" {
			t.Errorf("%s with a %d-byte config = %q", command, 14000*80, got)
		}
	}
	huge := filepath.Join(ws, ".git", "config")
	if err := os.Truncate(huge, gitrepo.MaxWorkTreeConfigBytes+1); err != nil {
		t.Fatal(err)
	}
	want := UnprotectedRepositoryReason + ": piko can't tell which repository it uses, as " + huge + " is longer than piko reads"
	for _, command := range commands {
		if got := UnprotectedRepository(command, nil, ws, ws); got != want {
			t.Errorf("%s with a config longer than gitrepo.MaxWorkTreeConfigBytes = %q, want %q", command, got, want)
		}
	}
}
