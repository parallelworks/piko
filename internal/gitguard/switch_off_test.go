package gitguard

import (
	"path"
	"slices"
	"testing"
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
		if got := DropsGitSwitchOff(command) != ""; got != want {
			t.Errorf("dropsGitSwitchOff(%q) = %v, want %v", command, got, want)
		}
	}
}
