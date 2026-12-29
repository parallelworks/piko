package gitguard

import (
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/testhome"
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

// A command that clears or overrides the variables carrying the switch-off is caught, wherever it does so, and everyday commands aren't.
func TestDropsSwitchOff(t *testing.T) {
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
		if got := DropsSwitchOff(command) != ""; got != want {
			t.Errorf("DropsSwitchOff(%q) = %v, want %v", command, got, want)
		}
	}
}

// The user's own environment entries come after the switch-off, so they still win, and the setting for bare repositories comes last.
func TestShellOverridesPutTheUsersEntriesAfterTheSwitchOff(t *testing.T) {
	isolateUserGit(t)
	ws := fspath.Canonicalize(t.TempDir())
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.sshCommand")
	t.Setenv("GIT_CONFIG_VALUE_0", "mine")
	got := ShellOverrides(t.Context(), ws, nil, false)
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
	if kept := ShellOverrides(t.Context(), ws, nil, true); kept["GIT_CONFIG_COUNT"] != "2" || kept["GIT_CONFIG_KEY_0"] != "core.sshCommand" {
		t.Errorf("keeping the programs: %v, want the user's entry and the bare setting only", kept)
	}
}

// isolateUserGit has git read only the global config a test writes into the home it returns.
func isolateUserGit(t *testing.T) string {
	t.Helper()
	home := testhome.Set(t)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, name := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_DIR", "GIT_WORK_TREE", "GIT_EDITOR", "GIT_SSH_COMMAND"} {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
	return home
}
