package gitguard

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
)

// Reading a nested repository's config asks only about a setting git runs a program from, not the ordinary ones a write is still asked about.
func TestConfigRunsProgram(t *testing.T) {
	for key, want := range map[[2]string]bool{
		{"merge.ff", "false"}:                            false,
		{"pager.branch", "false"}:                        false,
		{"diff.algorithm", "histogram"}:                  false,
		{"gpg.format", "ssh"}:                            false,
		{"alias.co", "checkout"}:                         false,
		{"submodule.x.update", "rebase"}:                 false,
		{"core.fsmonitor", "true"}:                       false,
		{"protocol.ext.allow", "never"}:                  false,
		{"protocol.https.allow", "always"}:               false,
		{"ssh.variant", "ssh"}:                           false,
		{"diff.tool", "vimdiff"}:                         false,
		{"core.fsmonitor", "touch x"}:                    true,
		{"pager.log", "touch x; less"}:                   true,
		{"alias.st", "!sh -c id"}:                        true,
		{"submodule.x.update", "!sh"}:                    true,
		{"diff.external", "./x"}:                         true,
		{"diff.pdf.textconv", "./x"}:                     true,
		{"merge.ours.driver", "./x"}:                     true,
		{"filter.lfs.smudge", "git-lfs smudge %f"}:       true,
		{"filter.x.process", "./x"}:                      true,
		{"credential.helper", "store"}:                   true,
		{"credential.https://e.com.helper", "./x"}:       true,
		{"gpg.program", "./x"}:                           true,
		{"gpg.ssh.program", "./x"}:                       true,
		{"gpg.ssh.defaultKeyCommand", "./x"}:             true,
		{"include.path", "true"}:                         true,
		{"includeif.gitdir:~/x.path", "y"}:               true,
		{"hook.probe.command", "./x"}:                    true,
		{"remote.origin.uploadpack", "./x"}:              true,
		{"protocol.ext.allow", "always"}:                 true,
		{"core.sshCommand", "./x"}:                       true,
		{"difftool.x.cmd", "./x"}:                        true,
		{"man.x.path", "./x"}:                            true,
		{"trailer.sign.command", "./x"}:                  true,
		{"sendemail.smtpserver", "/usr/local/bin/msmtp"}: true,
	} {
		if got := ConfigRunsProgram(key[0], key[1]); got != want {
			t.Errorf("ConfigRunsProgram(%q, %q) = %v, want %v", key[0], key[1], got, want)
		}
	}
	// A write is still checked against the broader list.
	if !namesGitProgram("merge.ff", "false") {
		t.Error("git config merge.ff false is no longer asked about")
	}
}

func TestNamesGitProgram(t *testing.T) {
	for key, want := range map[[2]string]bool{
		{"core.fsmonitor", "touch x"}:              true,
		{"core.fsmonitor", "true"}:                 false,
		{"core.fsmonitor", ""}:                     false,
		{"CORE.FsMonitor", ".git/hooks/query"}:     true,
		{"core.hooksPath", ".husky"}:               true,
		{"diff.tool.textconv", "x"}:                true,
		{"filter.lfs.smudge", "git-lfs smudge %f"}: true,
		{"gpg.ssh.program", "x"}:                   true,
		{"alias.st", "!sh"}:                        true,
		{"include.path", "../x"}:                   true,
		{"includeIf.gitdir:~/.path", "x"}:          true,
		{"hook.probe.command", "x"}:                true,
		{"remote.origin.uploadpack", "x"}:          true,
		{"remote.origin.url", "x"}:                 false,
		{"submodule.x.update", "!sh"}:              true,
		{"user.name", "x"}:                         false,
		{"core.bare", "false"}:                     false,
	} {
		if got := namesGitProgram(key[0], key[1]); got != want {
			t.Errorf("namesGitProgram(%q, %q) = %v, want %v", key[0], key[1], got, want)
		}
	}
}

func TestGitConfigWritesThatNameAProgramConfirm(t *testing.T) {
	ws := t.TempDir()
	for command, want := range map[string]string{
		"git config core.fsmonitor 'touch x; false'":               "core.fsmonitor",
		"git -C sub config --add alias.st '!sh -c id'":             "alias.st",
		"git config --global gpg.program ./x":                      "gpg.program",
		"git config set core.pager ./x":                            "core.pager",
		"git config --file .git/../x include.path y":               "include.path",
		"g''it config hook.probe.command ./x":                      "hook.probe.command",
		"git clone -c core.fsmonitor=./x https://example.com/r v":  "core.fsmonitor",
		"git clone --config=core.sshCommand=./x https://e.com/r v": "core.sshcommand",
		"git clone -ccore.hooksPath=h https://e.com/r v":           "core.hookspath",
		"git init --template=/tmp/t v":                             "--template /tmp/t",
		"git clone --template t https://e.com/r v":                 "--template t",
		"git config -t path core.fsmonitor /tmp/x.sh":              "core.fsmonitor",
		`git config core.fsmonitor "$(printf 'touch x')"`:          "core.fsmonitor",
		`git config core.fsmonitor "${V:-true}"`:                   "core.fsmonitor",
		"git clone -qc core.fsmonitor=./x https://e.com/r v":       "core.fsmonitor",
		"git clone --conf=core.fsmonitor=./x https://e.com/r v":    "core.fsmonitor",
		"git init --templ=/tmp/t v":                                "--template /tmp/t",
		"git -c init.templateDir=/tmp/t init v":                    "init.templatedir /tmp/t",
		"GIT_TEMPLATE_DIR=/tmp/t git init v":                       "init.templatedir /tmp/t",
		"git clone -o upstream https://e.com/r v":                  "",
		"git config core.fsmonitor true":                           "",
		"git config --get core.fsmonitor":                          "",
		"git config --unset core.fsmonitor":                        "",
		"git config get core.pager":                                "",
		"git config user.name me":                                  "",
		"git clone https://example.com/r v":                        "",
		"git clone -c user.name=me https://example.com/r v":        "",
		"git init --template= v":                                   "",
		"echo git config core.fsmonitor x":                         "",
	} {
		got := SetsProgram(command, ws, nil)
		if want == "" && got != "" || want != "" && got != ProgramConfigReason+": "+want {
			t.Errorf("SetsProgram(%q) = %q, want %q", command, got, want)
		}
	}
}

// A key, value or template the Bash tool's env gives is read as the same variable assigned in the command is.
func TestGitConfigWritesReadTheBashToolsEnv(t *testing.T) {
	ws := t.TempDir()
	for _, c := range []struct {
		written, command string
		env              map[string]string
		want             string
	}{
		{`X=core.hooksPath; git config "$X" /tmp/hooks`, `git config "$X" /tmp/hooks`, map[string]string{"X": "core.hooksPath"}, "core.hookspath"},
		{`X='core.fsmonitor ./run'; git config $X`, `git config $X`, map[string]string{"X": "core.fsmonitor ./run"}, "core.fsmonitor"},
		{`X=core.hooksPath=h; git clone -c "$X" https://e.com/r v`, `git clone -c "$X" https://e.com/r v`, map[string]string{"X": "core.hooksPath=h"}, "core.hookspath"},
		{"GIT_TEMPLATE_DIR=/tmp/t git init v", "git init v", map[string]string{"GIT_TEMPLATE_DIR": "/tmp/t"}, "init.templatedir /tmp/t"},
		{`X=user.name; git config "$X" me`, `git config "$X" me`, map[string]string{"X": "user.name"}, ""},
	} {
		want := ""
		if c.want != "" {
			want = ProgramConfigReason + ": " + c.want
		}
		if got := SetsProgram(c.written, ws, nil); got != want {
			t.Fatalf("SetsProgram(%q) = %q, want %q", c.written, got, want)
		}
		if got := SetsProgram(c.command, ws, c.env); got != want {
			t.Errorf("SetsProgram(%q) with env %v = %q, want %q as %q gets", c.command, c.env, got, want, c.written)
		}
	}
}

func TestGitAsksAboutAProgrammedRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and hooks by their executable bit")
	}
	ws := fspath.Canonicalize(t.TempDir())
	gitRepoAt(t, ws, "core.fsmonitor", ".git/hooks/query-watchman")
	at := func(name string) string { return filepath.Join(ws, name) }

	gitRepoAt(t, at("monitored"), "core.fsmonitor", "touch x; false")
	gitRepoAt(t, at("daemon"), "core.fsmonitor", "true")
	gitRepoAt(t, at("ordinary"), "merge.ff", "false", "pager.branch", "false", "alias.co", "checkout", "diff.algorithm", "histogram", "gpg.format", "ssh")
	gitRepoAt(t, at("indexhook"))
	writeHook(t, at("indexhook/.git/hooks"), "post-index-change", 0o755)
	gitRepoAt(t, at("committed"))
	writeHook(t, at("committed/.git/hooks"), "pre-commit", 0o755)
	writeHook(t, at("committed/.git/hooks"), "post-index-change.sample", 0o755)
	gitRepoAt(t, at("unexecutable"))
	writeHook(t, at("unexecutable/.git/hooks"), "pre-commit", 0o644)
	gitRepoAt(t, at("husky"), "core.hooksPath", ".husky")
	writeHook(t, at("husky/.husky"), "pre-commit", 0o755)
	gitRepoAt(t, at("confighook"), "hook.probe.command", "touch x", "hook.probe.event", "post-index-change")
	// A submodule's git directory lies in the workspace's own .git.
	gitRepoAt(t, at(".git/modules/sub"), "core.fsmonitor", "touch x; false")
	writeGitFile(t, at("sub"), "../.git/modules/sub/.git")
	// git status runs git in a nested repository's submodules too: one kept in its modules folder, and one its .gitmodules places.
	gitRepoAt(t, at("absorbed"))
	gitRepoAt(t, at("absorbed/.git/modules/s"), "core.fsmonitor", "touch x; false")
	gitRepoAt(t, at("listed"))
	writeTestFile(t, at("listed/.gitmodules"), "[submodule \"e\"]\n\tpath = e\n")
	gitRepoAt(t, at("listed/e"), "core.fsmonitor", "touch x; false")
	// One only its index records: no .gitmodules lists it, and git keeps it in its own .git folder.
	gitRepoAt(t, at("indexed"))
	gitRepoAt(t, at("indexed/s"), "core.fsmonitor", "touch x; false")
	commit := commitEmpty(t, at("indexed/s"), "s")
	addGitlink(t, at("indexed"), "", "s", commit)
	// One only an index the command names records.
	gitRepoAt(t, at("alternate"))
	gitRepoAt(t, at("alternate/s"), "core.fsmonitor", "touch x; false")
	addGitlink(t, at("alternate"), at("alternate/alt"), "s", commit)
	// One under the working tree core.worktree names, read from the .git folder.
	gitRepoAt(t, at("relocated"), "core.worktree", "../../tree")
	gitRepoAt(t, at("tree/m"), "core.fsmonitor", "touch x; false")
	addGitlink(t, at("relocated"), "", "m", commit)
	// One under the working tree config.worktree names, which git reads with extensions.worktreeConfig.
	gitRepoAt(t, at("perworktree"), "core.repositoryformatversion", "1", "extensions.worktreeConfig", "true")
	gitRepoAt(t, at("tree2/m"), "core.fsmonitor", "touch x; false")
	writeTestFile(t, at("perworktree/.git/config.worktree"), "[core]\n\tworktree = ../../tree2\n")
	addGitlink(t, at("perworktree"), "", "m", commit)
	// More submodules listed than piko reads repositories of, none checked out.
	gitRepoAt(t, at("many"))
	var modules strings.Builder
	for i := range MaxSubmodules + 1 {
		fmt.Fprintf(&modules, "[submodule \"m%d\"]\n\tpath = m%d\n", i, i)
	}
	writeTestFile(t, at("many/.gitmodules"), modules.String())
	// One under the directory git runs in, its working tree when --git-dir names the repository and nothing names a tree.
	gitRepoAt(t, at("gd"))
	gitRepoAt(t, at("top/s2"), "core.fsmonitor", "touch x; false")
	addGitlink(t, at("gd"), "", "s2", commit)
	gitRepoAt(t, at("large"))
	large, err := os.OpenFile(at("large/.git/config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := large.WriteString("#" + strings.Repeat(" ", gitrepo.MaxConfigBytes) + "\n[core]\n\tfsmonitor = x\n"); err != nil {
		t.Fatal(err)
	}
	large.Close()

	// git reads a comment to the end of its line, a backslash before the newline included, so the key on the next line counts.
	for name, after := range map[string]string{
		"aftercomment":      "[x]\n# note \\\n[core]\n\tfsmonitor = touch x; false\n",
		"aftervaluecomment": "[core]\n\tbare = false ; note \\\n\tfsmonitor = touch x; false\n",
	} {
		gitRepoAt(t, at(name))
		config, err := os.ReadFile(at(name + "/.git/config"))
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, at(name+"/.git/config"), string(config)+after)
	}
	monitored := ProgrammedRepositoryReason + ": " + at("monitored/.git/config") + " sets core.fsmonitor"
	for _, c := range []struct{ command, want string }{
		{"git log", ""},
		{"git status", ""},
		{"git -C monitored log", monitored},
		{"git -C aftercomment status", ProgrammedRepositoryReason + ": " + at("aftercomment/.git/config") + " sets core.fsmonitor"},
		{"git -C aftervaluecomment status", ProgrammedRepositoryReason + ": " + at("aftervaluecomment/.git/config") + " sets core.fsmonitor"},
		{"cd monitored && git status", monitored},
		{"git --git-dir=monitored/.git log", monitored},
		{"git -C daemon status", ""},
		{"git -C ordinary status", ""},
		{"git -C ordinary commit -m x", ""},
		{"git -C indexhook status", ProgrammedRepositoryReason + ": " + at("indexhook/.git/hooks/post-index-change") + " is a hook git may run"},
		{"git -C indexhook diff", ProgrammedRepositoryReason + ": " + at("indexhook/.git/hooks/post-index-change") + " is a hook git may run"},
		{"git -C indexhook log", ""},
		{"git -C committed status", ""},
		{"git -C committed commit -m x", ProgrammedRepositoryReason + ": " + at("committed/.git/hooks/pre-commit") + " is a hook git may run"},
		{"git -C unexecutable commit -m x", ""},
		{"git -C husky log", ""},
		{"git -C husky commit -m x", ProgrammedRepositoryReason + ": " + at("husky/.husky/pre-commit") + " is a hook git may run"},
		{"git -C confighook log", ProgrammedRepositoryReason + ": " + at("confighook/.git/config") + " sets hook.probe.command"},
		{"git -C sub status", ""},
		{"git -C indexhook describe --dirty", ProgrammedRepositoryReason + ": " + at("indexhook/.git/hooks/post-index-change") + " is a hook git may run"},
		{"git -C absorbed status", ProgrammedRepositoryReason + ": " + at("absorbed/.git/modules/s/.git/config") + " sets core.fsmonitor"},
		{"git -C listed status", ProgrammedRepositoryReason + ": " + at("listed/e/.git/config") + " sets core.fsmonitor"},
		{"git -C indexed status", ProgrammedRepositoryReason + ": " + at("indexed/s/.git/config") + " sets core.fsmonitor"},
		{"git -C alternate status", ""},
		{"GIT_INDEX_FILE=alt git -C alternate status", ProgrammedRepositoryReason + ": " + at("alternate/s/.git/config") + " sets core.fsmonitor"},
		{"env GIT_INDEX_FILE=alt git -C alternate status", ProgrammedRepositoryReason + ": " + at("alternate/s/.git/config") + " sets core.fsmonitor"},
		{"git -C relocated status", ProgrammedRepositoryReason + ": " + at("tree/m/.git/config") + " sets core.fsmonitor"},
		{"git -C perworktree status", ProgrammedRepositoryReason + ": " + at("tree2/m/.git/config") + " sets core.fsmonitor"},
		{"git -C many status", ""},
		{"cd top && git --git-dir=../gd/.git status", ProgrammedRepositoryReason + ": " + at("top/s2/.git/config") + " sets core.fsmonitor"},
		{"git --git-dir=gd/.git --work-tree=top status", ProgrammedRepositoryReason + ": " + at("top/s2/.git/config") + " sets core.fsmonitor"},
		{"GIT_WORK_TREE=top git --git-dir=gd/.git status", ProgrammedRepositoryReason + ": " + at("top/s2/.git/config") + " sets core.fsmonitor"},
		{"git --git-dir=gd/.git status", ""},
		{"git -C large log", ProgrammedRepositoryReason + ": " + at("large/.git/config") + " is larger than piko reads"},
		{"tar xf x.tar && git -C fresh status", UnprotectedRepositoryReason + ": it runs git in " + at("fresh") + ", which doesn't exist until the command runs"},
		{"mkdir fresh && git -C fresh init", ""},
	} {
		if got := UnprotectedRepository(c.command, nil, ws, ws); got != c.want {
			t.Errorf("%s = %q, want %q", c.command, got, c.want)
		}
	}
}

// git checks a relative GIT_COMMON_DIR from where it starts and reads its config from there or, once it moves there, from its working tree's root, so the guard reads the config at each.
func TestGitAsksAboutTheCommonDirectoryAtTheWorkingTreesRoot(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and reads commands as bash")
	}
	ws := fspath.Canonicalize(t.TempDir())
	gitRepoAt(t, ws)
	at := func(name string) string { return filepath.Join(ws, name) }
	// From a/b/c/d, where git starts, x and y lead to ordinary repositories; from the working tree's root, x leads to one whose config runs a program.
	gitRepoAt(t, at("a/b/c/d/x"))
	gitRepoAt(t, at("a/b/c/d/y"))
	gitRepoAt(t, at("x"), "core.fsmonitor", "touch x; false")
	gitRepoAt(t, at("a/b/c/x"), "core.fsmonitor", "touch x; false")
	gitRepoAt(t, at("y"))
	sets := func(repo string) string {
		return ProgrammedRepositoryReason + ": " + filepath.Join(at(repo), ".git", "config") + " sets core.fsmonitor"
	}
	for _, c := range []struct {
		command string
		env     map[string]string
		want    string
	}{
		{"GIT_COMMON_DIR=x/.git git -C a/b/c/d status", nil, sets("x")},
		{"git -C a/b/c/d status", map[string]string{"GIT_COMMON_DIR": "x/.git"}, sets("x")},
		{"GIT_DIR=" + at(".git") + " GIT_WORK_TREE=.. GIT_COMMON_DIR=x/.git git -C a/b/c/d status", nil, sets("a/b/c/x")},
		{"GIT_COMMON_DIR=y/.git git -C a/b/c/d status", nil, ""},
	} {
		if got := UnprotectedRepository(c.command, c.env, ws, ws); got != c.want {
			t.Errorf("%s (env %v) = %q, want %q", c.command, c.env, got, c.want)
		}
	}
}

// git passes over a .git folder whose objects it can't search and uses the repository above it, so the guard reads that one's config.
func TestGitAsksAboutTheRepositoryPastAFolderGitPassesOver(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and access(X_OK) as git reads it")
	}
	ws := fspath.Canonicalize(t.TempDir())
	gitRepoAt(t, ws)
	at := func(name string) string { return filepath.Join(ws, name) }
	gitRepoAt(t, at("x"), "core.fsmonitor", "touch x; false")
	writeTestFile(t, at("x/e/.git/HEAD"), "ref: refs/heads/main\n")
	writeTestFile(t, at("x/e/.git/objects"), "")
	if err := os.MkdirAll(at("x/e/.git/refs"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := ProgrammedRepositoryReason + ": " + at("x/.git/config") + " sets core.fsmonitor"
	if got := UnprotectedRepository("git -C x/e status", nil, ws, ws); got != want {
		t.Errorf("git -C x/e status = %q, want %q", got, want)
	}
	// One git passes over is read too: chmod +x on its objects makes git take it.
	writeTestFile(t, at("y/.git/HEAD"), "ref: refs/heads/main\n")
	writeTestFile(t, at("y/.git/objects"), "")
	writeTestFile(t, at("y/.git/config"), "[core]\n\tfsmonitor = ./monitor\n")
	if err := os.MkdirAll(at("y/.git/refs"), 0o755); err != nil {
		t.Fatal(err)
	}
	want = ProgrammedRepositoryReason + ": " + at("y/.git/config") + " sets core.fsmonitor"
	if got := UnprotectedRepository("chmod +x y/.git/objects && git -C y status", nil, ws, ws); got != want {
		t.Errorf("chmod +x y/.git/objects && git -C y status = %q, want %q", got, want)
	}
}

// git that xargs runs is asked about whatever subcommand it is given, as xargs fills in its arguments as it runs: they can set config that names a program, or a template that brings hooks.
func TestGitAsksAboutGitThatXargsFillsIn(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and reads commands as bash")
	}
	ws := fspath.Canonicalize(t.TempDir())
	gitRepoAt(t, ws)
	for _, command := range []string{
		"echo core.fsmonitor ./x | xargs git config",
		"echo --template=./t r | xargs git init",
		"echo -c core.fsmonitor=./x URL d | xargs git clone",
		"find . -name '*.go' | xargs git add",
	} {
		if got := UnprotectedRepository(command, nil, ws, ws); !strings.HasPrefix(got, UnprotectedRepositoryReason) {
			t.Errorf("%s = %q, want it asked about", command, got)
		}
	}
}

// A script that git runs in is asked about by the variables an env before its shell gives it, past a command piko doesn't list as a wrapper too.
func TestGitAsksAboutAScriptsVariablesPastAnUnlistedCommand(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs git, and reads commands as bash")
	}
	ws := fspath.Canonicalize(t.TempDir())
	gitRepoAt(t, ws)
	gitRepoAt(t, filepath.Join(ws, "x"))
	if err := os.Rename(filepath.Join(ws, "x", ".git"), filepath.Join(ws, "x", ".g")); err != nil {
		t.Fatal(err)
	}
	for command, asked := range map[string]bool{
		"env GIT_DIR=x/.g sh -c 'git status'":                           true,
		"env caffeinate env GIT_DIR=x/.g sh -c 'git status'":            true,
		"nice arch -arm64 env GIT_COMMON_DIR=x/.g bash -c 'git status'": true,
		"nice find . -exec env GIT_DIR=x/.g sh -c 'git status' \\;":     true,
		"env caffeinate env A=1 sh -c 'git status'":                     false,
	} {
		if got := UnprotectedRepository(command, nil, ws, ws); strings.HasPrefix(got, UnprotectedRepositoryReason) != asked {
			t.Errorf("%s = %q, want it asked about: %v", command, got, asked)
		}
	}
}

// gitRepoAt makes a real repository at dir, with config set from pairs.
func gitRepoAt(t *testing.T, dir string, pairs ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-q")
	for i := 0; i+1 < len(pairs); i += 2 {
		runGit(t, dir, "config", pairs[i], pairs[i+1])
	}
}

// addGitlink records path as a submodule at commit in repo's index, or in index when it isn't "".
func addGitlink(t *testing.T, repo, index, path, commit string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "-C", repo, "update-index", "--add", "--cacheinfo", "160000,"+commit+","+path)
	cmd.Env = os.Environ()
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update-index: %v %s", err, out)
	}
}

func writeHook(t *testing.T, dir, name string, mode os.FileMode) {
	t.Helper()
	writeTestFile(t, filepath.Join(dir, name), "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
		t.Fatal(err)
	}
}

func commitEmpty(t *testing.T, dir, message string) string {
	t.Helper()
	runGit(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", message)
	return runGit(t, dir, "rev-parse", "HEAD")
}
