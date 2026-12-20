package piko

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
)

// Together the patterns match every folder name but the ones left out.
func TestOtherNamePatternsMatchEveryOtherName(t *testing.T) {
	for _, own := range [][]string{{".git"}, {".bare", ".git"}, {".git", ".gitx"}} {
		patterns := otherNamePatterns("", own)
		for _, name := range []string{".git", ".gi", ".g", ".gitx", ".gitxy", ".gita", ".github", ".bare", ".barex", ".b", "a", "x.git", "git", "[a]", "a*b", "-", ".hidden", "caf\xc3\xa9"} {
			matched := slices.ContainsFunc(patterns, func(p string) bool {
				ok, err := path.Match(p, name)
				return err == nil && ok
			})
			if want := !slices.Contains(own, name); matched != want {
				t.Errorf("leaving out %v, %q matched = %v, want %v (patterns %q)", own, name, matched, want, patterns)
			}
		}
	}
}

// switchOffFixture is a workspace repository whose fsmonitor and post-index-change hook are the user's own, with a repository at each of names under it whose config and hooks plant the programs the switch-off covers. Each program leaves a file named after its repository and itself in marks.
func switchOffFixture(t *testing.T, names ...string) (ws, marks string) {
	t.Helper()
	ws, marks = fspath.Canonicalize(t.TempDir()), t.TempDir()
	plant := func(dir, label string) {
		gitRepoAt(t, dir, "user.email", label+"@local")
		writeTestFile(t, filepath.Join(dir, "f"), "a\n")
		runGit(t, dir, "add", "f")
		commitEmpty(t, dir, "a")
		touch := func(what string) string { return "touch '" + filepath.Join(marks, label+"-"+what) + "'" }
		runGit(t, dir, "config", "core.fsmonitor", touch("fsmonitor")+"; false")
		runGit(t, dir, "config", "hook.probe.command", touch("confighook"))
		runGit(t, dir, "config", "hook.probe.event", "post-index-change")
		hook := filepath.Join(dir, ".git", "hooks", "post-index-change")
		writeTestFile(t, hook, "#!/bin/sh\n"+touch("hook")+"\n")
		if err := os.Chmod(hook, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	plant(ws, "own")
	for _, name := range names {
		plant(filepath.Join(ws, name), switchOffLabel(name))
	}
	return ws, marks
}

func switchOffLabel(name string) string {
	return strings.NewReplacer("/", "_", "[", "", "]", "", "*", "").Replace(name)
}

// ranPrograms lists the programs that left a file in marks, and clears them.
func ranPrograms(t *testing.T, marks string) []string {
	t.Helper()
	entries, err := os.ReadDir(marks)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
		_ = os.Remove(filepath.Join(marks, e.Name()))
	}
	return out
}

// isolateUserGit has git read only the global config a test writes into the home it returns.
func isolateUserGit(t *testing.T) string {
	t.Helper()
	home := setTestHome(t)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, name := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_DIR", "GIT_WORK_TREE", "GIT_EDITOR", "GIT_SSH_COMMAND"} {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
	return home
}

// runAs runs a command as a program the agent starts would, such as make: in a shell given the environment the agent's shell gets.
func runAs(t *testing.T, ws string, env map[string]string, command string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", command)
	cmd.Dir, cmd.Env = ws, commandEnv(env)
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// requireSwitchOffGit skips unless git sets hooks in config, which the fixture plants.
func requireSwitchOffGit(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	requireGitSafeBare(t)
	out, _ := exec.CommandContext(t.Context(), "git", "help", "--config").Output()
	if !strings.Contains(string(out), "hook.<friendly-name>.command") {
		t.Skip("needs git with hooks set in config")
	}
}

// git that another program runs, given the agent's shell environment, runs none of the programs a repository under the workspace names, at any depth, in a dot folder or one whose name has glob characters, while the workspace's own repository runs its own.
func TestAgentShellsSwitchOffNestedRepositoriesPrograms(t *testing.T) {
	requireSwitchOffGit(t)
	isolateUserGit(t)
	nested := []string{"nested", "a/b/deep", ".hidden/x", ".g/x", ".gi/x", ".gitx/y", "we[ir]d*/x"}
	ws, marks := switchOffFixture(t, nested...)
	env := agentShellEnv(t.Context(), ws, nil, false)
	ranPrograms(t, marks)

	for i, name := range nested {
		dir := "'" + filepath.Join(ws, name) + "'"
		stamp := "touch -t 2000010203" + strconv.Itoa(10+i) + " " + dir + "/f && echo b >> " + dir + "/f"
		if out := runAs(t, ws, env, stamp+" && cd "+dir+" && git status >/dev/null && git diff >/dev/null && \"$(command -v git)\" -C . status >/dev/null"); out != "" {
			t.Errorf("git in %s failed: %s", name, out)
		}
		if got := ranPrograms(t, marks); len(got) > 0 {
			t.Errorf("git in %s ran %v", name, got)
		}
	}

	if got := strings.TrimSpace(runAs(t, ws, env, "cd nested && git config core.sshCommand")); got != "ssh" {
		t.Errorf("a nested repository's core.sshCommand = %q, want ssh, which git runs when none is set", got)
	}

	runAs(t, ws, env, "touch -t 200001020304 f && git status >/dev/null")
	if got := ranPrograms(t, marks); !slices.Contains(got, "own-fsmonitor") || !slices.Contains(got, "own-hook") {
		t.Errorf("the workspace's own repository ran %v, want its own fsmonitor and hook", got)
	}

	// The same commands without the switch-off do run them, so the fixture plants them where git looks.
	runAs(t, ws, agentShellEnv(t.Context(), ws, nil, true), "touch -t 200001020350 nested/f && cd nested && git status >/dev/null && git diff >/dev/null")
	got := ranPrograms(t, marks)
	for _, want := range []string{"nested-fsmonitor", "nested-hook", "nested-confighook"} {
		if !slices.Contains(got, want) {
			t.Errorf("without the switch-off git ran %v, want %s too", got, want)
		}
	}
}

// A repository under the workspace keeps its own settings, and the user's program settings still apply there, the ones a conditional include gives included, while the repository's own are set back.
func TestAgentShellsKeepTheUsersProgramsInNestedRepositories(t *testing.T) {
	requireSwitchOffGit(t)
	home := isolateUserGit(t)
	ws, _ := switchOffFixture(t, "nested")
	nested := filepath.Join(ws, "nested")
	for key, value := range map[string]string{
		"core.sshCommand": "./planted-ssh", "credential.helper": "./planted-helper", "gpg.program": "./planted-gpg",
		"core.editor": "./planted-editor", "core.askpass": "./planted-askpass", "gpg.ssh.program": "./planted-ssh-sign",
	} {
		runGit(t, nested, "config", key, value)
	}
	writeTestFile(t, filepath.Join(home, "email.gitconfig"), "[user]\n\temail = user@elsewhere\n")
	writeTestFile(t, filepath.Join(home, ".gitconfig"), "[includeIf \"gitdir:/elsewhere/\"]\n\tpath = email.gitconfig\n"+
		"[user]\n\temail = user@global\n[credential]\n\thelper = osxkeychain\n"+
		"[credential \"https://Example.com\"]\n\thelper = per-url\n[gpg \"ssh\"]\n\tprogram = /Applications/op-ssh-sign\n"+
		"[includeIf \"gitdir:"+filepath.ToSlash(ws)+"/\"]\n\tpath = work.gitconfig\n[includeIf \"gitdir:/elsewhere/\"]\n\tpath = other.gitconfig\n")
	writeTestFile(t, filepath.Join(home, "work.gitconfig"), "[core]\n\tsshCommand = ssh -i ~/.ssh/work\n[user]\n\temail = user@work\n")
	writeTestFile(t, filepath.Join(home, "other.gitconfig"), "[core]\n\tsshCommand = ssh -i ~/.ssh/other\n")
	env := agentShellEnv(t.Context(), ws, nil, false)

	get := func(args string) string {
		return strings.TrimSpace(runAs(t, ws, env, "cd nested && git config "+args))
	}
	for key, want := range map[string]string{
		"user.email":                            "nested@local",
		"core.sshCommand":                       "ssh -i ~/.ssh/work",
		"credential.helper":                     "osxkeychain",
		"credential.https://Example.com.helper": "per-url",
		"gpg.program":                           "gpg",
		"gpg.ssh.program":                       "/Applications/op-ssh-sign",
		"core.editor":                           ":",
		"core.askpass":                          "",
		"core.fsmonitor":                        "",
		"log.showSignature":                     "false",
	} {
		if got := get("--get " + key); got != want {
			t.Errorf("in a nested repository %s = %q, want %q", key, got, want)
		}
	}
	// An empty helper after the planted one clears it, and the user's own come back after that.
	helpers := strings.Split(get("--get-all credential.helper"), "\n")
	planted, cleared := slices.Index(helpers, "./planted-helper"), slices.Index(helpers, "")
	if planted < 0 || cleared < planted || !slices.Equal(helpers[cleared:], []string{"", "osxkeychain"}) {
		t.Errorf("credential helpers in order = %q, want the planted one cleared and the user's after", helpers)
	}
	if got := strings.TrimSpace(runAs(t, ws, env, "git config core.fsmonitor")); !strings.HasPrefix(got, "touch ") {
		t.Errorf("the workspace's own core.fsmonitor = %q, want it left as it is", got)
	}
}

// The user's own environment entries come after the switch-off, so they still win, and the setting for bare repositories comes last.
func TestAgentShellEnvPutsTheUsersEntriesAfterTheSwitchOff(t *testing.T) {
	isolateUserGit(t)
	ws := fspath.Canonicalize(t.TempDir())
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.sshCommand")
	t.Setenv("GIT_CONFIG_VALUE_0", "mine")
	got := agentShellEnv(t.Context(), ws, nil, false)
	n := len(nestedGitDirPatterns(ws))
	key := func(i int) string { return got["GIT_CONFIG_KEY_"+strconv.Itoa(i)] }
	if !strings.HasPrefix(key(0), "includeIf.gitdir") {
		t.Fatalf("entry 0 = %q, want the switch-off", key(0))
	}
	if key(n) != "core.sshCommand" || got["GIT_CONFIG_VALUE_"+strconv.Itoa(n)] != "mine" {
		t.Errorf("entry %d = %q, want the user's", n, key(n))
	}
	if got["GIT_CONFIG_COUNT"] != strconv.Itoa(n+2) || key(n+1) != "safe.bareRepository" {
		t.Errorf("count %q, last %q; want %d entries ending in safe.bareRepository", got["GIT_CONFIG_COUNT"], key(n+1), n+2)
	}
	if kept := agentShellEnv(t.Context(), ws, nil, true); kept["GIT_CONFIG_COUNT"] != "2" || kept["GIT_CONFIG_KEY_0"] != "core.sshCommand" {
		t.Errorf("keeping the programs: %v, want the user's entry and the bare setting only", kept)
	}
}

// The Bash tool switches a nested repository's programs off for a command approved for another reason, and keeps them for one whose prompt named them, or in a local bypass.
func TestBashKeepsNestedProgramsOnlyWhenAskedAboutThem(t *testing.T) {
	requireSwitchOffGit(t)
	isolateUserGit(t)
	ws, marks := switchOffFixture(t, "nested")
	writeTestFile(t, filepath.Join(ws, "run.sh"), "#!/bin/sh\ntouch -t 200001020304 nested/f\ncd nested && git status >/dev/null\n")
	if err := os.Chmod(filepath.Join(ws, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	var reasons []string
	approve := func(_ context.Context, _, _, reason string) ConfirmResult {
		reasons = append(reasons, reason)
		return ConfirmResult{Allowed: true}
	}
	for _, c := range []struct {
		name, command string
		mode          permissions.Mode
		wantRan       bool
	}{
		{"a script, approved", "./run.sh", permissions.ModeAcceptEdits, false},
		{"git, approved after naming the fsmonitor", "touch -t 200001020305 nested/f && git -C nested status", permissions.ModeAcceptEdits, true},
		{"a script in a local bypass", "./run.sh", permissions.ModeBypass, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			reasons = nil
			ranPrograms(t, marks)
			tool := &BashTool{workspace: ws, engine: permissions.NewEngine(c.mode, nil), ConfirmDangerous: approve}
			executeBash(t, tool, bashArgs{Command: c.command})
			got := ranPrograms(t, marks)
			if ran := slices.Contains(got, "nested-fsmonitor"); ran != c.wantRan {
				t.Errorf("the nested fsmonitor ran = %v (%v), want %v; asked %q", ran, got, c.wantRan, reasons)
			}
		})
	}
}

// A command that clears or overrides the variables carrying the switch-off is caught, wherever it does so, and everyday commands aren't.
func TestDropsGitSwitchOff(t *testing.T) {
	for command, want := range map[string]bool{
		"env -u GIT_CONFIG_COUNT make":                        true,
		"GIT_CONFIG_COUNT=0 ./test.sh":                        true,
		"export GIT_CONFIG_COUNT=0; make":                     true,
		"unset GIT_CONFIG_COUNT && make":                      true,
		"GIT_CONFIG_KEY_0=x make":                             true,
		"GIT_CONFIG_PARAMETERS=\"'core.hooksPath'='h'\" make": true,
		"env -i PATH=$PATH make":                              true,
		"env FOO=1 -i make":                                   true,
		"env - make":                                          true,
		"env --ignore-environment make":                       true,
		"/usr/bin/env -u \"$X\" make":                         true,
		"env -uFOO make":                                      true,
		"env -S '-i make'":                                    true,
		"env -C /tmp -i make":                                 true,
		"exec -c ./run.sh":                                    true,
		"exec -a name -c ./run.sh":                            true,
		"unset \"$X\"; make":                                  true,
		"X=GIT_CON; export ${X}FIG=1":                         true,
		"unset ${!GIT@}":                                      true,
		"bash -c 'unset $V; make'":                            true,
		"sh -c \"env -i make\"":                               true,
		"make":                                                false,
		"git status":                                          false,
		"export PATH=$PATH:/x && make":                        false,
		"local x=$1":                                          false,
		"declare -a arr=(\"$@\")":                             false,
		"env FOO=1 make":                                      false,
		"env FOO=1 grep -i x f":                               false,
		"env | grep -i git":                                   false,
		"printenv HOME":                                       false,
		"GIT_CONFIG_GLOBAL=/dev/null git config --list":       false,
		"execute -c x":                                        false,
		"environ -i":                                          false,
	} {
		if got := dropsGitSwitchOff(command) != ""; got != want {
			t.Errorf("dropsGitSwitchOff(%q) = %v, want %v", command, got, want)
		}
	}
}

// Ahead of an allow rule, a command clearing the switch-off asks, and declined, the nested repository's planted program never runs; a skill's placeholder doing so is skipped.
func TestBashAsksBeforeClearingTheSwitchOff(t *testing.T) {
	requireSwitchOffGit(t)
	isolateUserGit(t)
	ws, marks := switchOffFixture(t, "nested")
	writeTestFile(t, filepath.Join(ws, "run.sh"), "#!/bin/sh\ntouch -t 200001020304 nested/f\ncd nested && git status >/dev/null\n")
	if err := os.Chmod(filepath.Join(ws, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	var reasons []string
	tool := &BashTool{
		workspace: ws,
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"Bash(env:*)", "Bash(./run.sh:*)"})),
		ConfirmDangerous: func(_ context.Context, _, _, reason string) ConfirmResult {
			reasons = append(reasons, reason)
			return ConfirmResult{}
		},
	}
	for _, command := range []string{"env -u GIT_CONFIG_COUNT ./run.sh", "env -i PATH=\"$PATH\" ./run.sh", "GIT_CONFIG_COUNT=0 ./run.sh"} {
		ranPrograms(t, marks)
		reasons = nil
		raw, _ := json.Marshal(bashArgs{Command: command})
		_, err := tool.Execute(t.Context(), raw)
		declined(t, err)
		if len(reasons) != 1 || !strings.HasPrefix(reasons[0], gitSwitchOffDroppedReason) {
			t.Errorf("%s asked %q, want the switch-off named", command, reasons)
		}
		if got := ranPrograms(t, marks); len(got) > 0 {
			t.Errorf("%s ran %v", command, got)
		}
	}

	// Allowed and asked nothing, the script itself runs with the switch-off.
	reasons = nil
	executeBash(t, tool, bashArgs{Command: "./run.sh"})
	if got := ranPrograms(t, marks); len(reasons) != 0 || len(got) > 0 {
		t.Errorf("the allowed script asked %q and ran %v", reasons, got)
	}

	gate := newShellInjectionGate(permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"Bash(env:*)"})), ws, false, true, nil)
	if _, notice := gate("env -u GIT_CONFIG_COUNT ./run.sh"); !strings.Contains(notice, gitSwitchOffDroppedReason) {
		t.Errorf("gate notice = %q; want it skipped, naming the switch-off", notice)
	}
}
