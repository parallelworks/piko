package gitguard

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/testhome"
)

func TestMetadataRootsGiveEachReadingOfAName(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs folder names that end in white space")
	}
	for name, c := range map[string]struct{ dotGit, commonDir, want string }{
		"plain names":                     {"gitdir: store\n", "common\n", "/.git /store /store/common"},
		"the git directory's, in a space": {"gitdir: store \n", "common\n", "/.git /store /store_ /store_/common"},
		"the common one's, in a tab":      {"gitdir: store\n", "common\t\n", "/.git /store /store/common /store/common>"},
	} {
		t.Run(name, func(t *testing.T) {
			ws := fspath.Canonicalize(t.TempDir())
			testhome.WriteFile(t, filepath.Join(ws, ".git"), c.dotGit)
			gitDir := strings.TrimSuffix(strings.TrimPrefix(c.dotGit, "gitdir: "), "\n")
			testhome.WriteFile(t, filepath.Join(ws, gitDir, "commondir"), c.commonDir)
			var got []string
			for _, root := range MetadataRoots(filepath.Join(ws, ".git")) {
				got = append(got, strings.NewReplacer(ws, "", " ", "_", "\t", ">").Replace(root))
			}
			if want := strings.Fields(c.want); !slices.Equal(got, want) {
				t.Errorf("MetadataRoots = %q, want %q", got, want)
			}
		})
	}
}

func TestRepositoryBaselineReadsAGitDirectoryWhoseNameEndsInASpace(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and folder names that end in white space")
	}
	ws := fspath.Canonicalize(t.TempDir())
	testhome.Git(t, ws, "init", "-q", "--separate-git-dir", filepath.Join(ws, "store "), ws)
	b := &Baseline{}
	b.Capture(ws)
	testhome.Git(t, ws, "config", "core.fsmonitor", "touch x; false")
	if reason, _ := b.Check(ws); !strings.Contains(reason, "core.fsmonitor") {
		t.Errorf("a program the config gained: %q, want it named", reason)
	}
}

// git ends the name of the common directory at the NUL byte, and runs what the config there names.
func TestGitAsksAboutACommonDirectoryNamedBeforeANULByte(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	ws := fspath.Canonicalize(t.TempDir())
	testhome.RepoAt(t, ws)
	nested := filepath.Join(ws, "nested")
	testhome.RepoAt(t, nested, "core.fsmonitor", "touch x; false")
	testhome.WriteFile(t, filepath.Join(nested, ".git", "commondir"), "../.git\x00more\n")
	if got := UnprotectedRepository("git -C nested status", nil, ws, ws); !strings.Contains(got, "core.fsmonitor") {
		t.Errorf("git status in a repository that names an fsmonitor: %q, want it named", got)
	}
}
