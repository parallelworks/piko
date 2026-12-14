package ossandbox

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func testPolicy() Policy {
	return Policy{
		Writable:      []string{"/ws", "/tmp"},
		Locked:        []string{"/home/u/.config/pw"},
		Unlocked:      []string{"/state/code-worktrees/a/repo"},
		Protected:     []string{"/ws/.agents"},
		Git:           []string{"/ws/.git", "/ws/.agents/worktrees/w/.git"},
		Dirs:          []string{"/home/u/.agents"},
		NoGit:         []string{"/ws"},
		Programs:      []string{"/ws/.agents/worktrees/w/.venv/bin"},
		Links:         []string{"/var"},
		Unprotected:   []string{"/ws/.agents/worktrees"},
		StateDir:      "/state",
		StateReadable: []string{"/state/code-git"},
		Sockets:       []string{"/run/allowed.sock"},
		Localhost:     true,
	}
}

// profileOf splits sandbox-exec's arguments into the profile and its parameters.
func profileOf(t *testing.T, args []string) (string, map[string]string) {
	t.Helper()
	params := map[string]string{}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-D":
			key, value, _ := strings.Cut(args[i+1], "=")
			params[key] = value
			i++
		case "-p":
			if i != len(args)-2 {
				t.Fatalf("the profile isn't last: %q", args[i:])
			}
			return args[i+1], params
		}
	}
	t.Fatal("no profile")
	return "", nil
}

var paramRef = regexp.MustCompile(`\(param "([^"]+)"\)`)

func TestSeatbeltPathsRideInParameters(t *testing.T) {
	p := testPolicy()
	profile, params := profileOf(t, seatbeltArgs(p))
	for _, path := range slices.Concat(p.Writable, p.Locked, p.Unlocked, p.Protected, p.Unprotected, p.Git, p.Programs, p.NoGit, p.Links, p.StateReadable, p.Sockets, []string{p.StateDir}) {
		if strings.Contains(profile, `"`+path) {
			t.Errorf("%s is in the profile's text", path)
		}
		if !slices.Contains(slices.Collect(maps.Values(params)), path) {
			t.Errorf("%s is no parameter", path)
		}
	}
	for _, m := range paramRef.FindAllStringSubmatch(profile, -1) {
		if _, ok := params[m[1]]; !ok {
			t.Errorf("the profile names parameter %s, which isn't set; sandbox-exec refuses such a profile", m[1])
		}
	}
}

// Seatbelt takes the last rule that matches, so a carve-out must follow what it carves.
func TestSeatbeltCarveOutsFollowTheirRules(t *testing.T) {
	p := testPolicy()
	profile, params := profileOf(t, seatbeltArgs(p))
	line := func(action, path string) int {
		t.Helper()
		for i, l := range strings.Split(profile, "\n") {
			if !strings.HasPrefix(l, "("+action+" file-write*") {
				continue
			}
			for _, m := range paramRef.FindAllStringSubmatch(l, -1) {
				if params[m[1]] == path {
					return i
				}
			}
		}
		t.Fatalf("no %s rule for %s", action, path)
		return 0
	}
	order := []int{
		line("allow", "/ws"),
		line("deny", "/state"),
		line("deny", "/home/u/.config/pw"),
		line("allow", "/state/code-worktrees/a/repo"),
		line("deny", "/ws/.agents"),
		line("allow", "/ws/.agents/worktrees"),
		line("deny", "/ws/.agents/worktrees/w/.git"),
		line("deny", "/ws/.agents/worktrees/w/.venv/bin"),
	}
	if !slices.IsSorted(order) || order[1] != order[2] {
		t.Errorf("rule lines %v aren't in carve-out order", order)
	}
	lines := strings.Split(profile, "\n")
	gitDeny := order[len(order)-1]
	for _, l := range lines[gitDeny:] {
		if strings.HasPrefix(l, "(allow file-write") {
			t.Errorf("%q follows the git state's denial", l)
		}
	}
	for _, folder := range []string{"/ws/.agents/worktrees/w", "/ws", "/ws/.agents/worktrees/w/.venv"} {
		if !slices.ContainsFunc(lines, func(l string) bool {
			m := paramRef.FindStringSubmatch(l)
			return strings.HasPrefix(l, "(deny file-write-unlink") && m != nil && params[m[1]] == folder
		}) {
			t.Errorf("%s, above a repository's git state, can be renamed", folder)
		}
	}
	stateSocket := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "(deny network-outbound (remote unix-socket") })
	lastAllow := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "(allow network") {
			lastAllow = i
		}
	}
	if stateSocket < lastAllow {
		t.Error("an allowance follows the state directory's socket denial")
	}
	firstUnlink := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "(deny file-write-unlink") })
	for _, l := range lines[firstUnlink:] {
		if strings.HasPrefix(l, "(allow") {
			t.Errorf("%q follows the rename denials", l)
		}
	}
}

func TestSeatbeltNetwork(t *testing.T) {
	for name, c := range map[string]struct {
		network, localhost bool
		want, not          []string
	}{
		"off":       {not: []string{`(remote ip`, `(local ip`}},
		"localhost": {localhost: true, want: []string{`(remote ip "localhost:*")`}, not: []string{`"*:*"`, "trustd"}},
		"network":   {network: true, want: []string{`(remote ip "*:*")`, "trustd", "mDNSResponder"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := testPolicy()
			p.Network, p.Localhost = c.network, c.localhost
			profile, _ := profileOf(t, seatbeltArgs(p))
			for _, s := range c.want {
				if !strings.Contains(profile, s) {
					t.Errorf("the profile lacks %s", s)
				}
			}
			for _, s := range c.not {
				if strings.Contains(profile, s) {
					t.Errorf("the profile holds %s", s)
				}
			}
			if strings.Contains(profile, "(allow network-outbound (remote unix-socket)") || strings.Contains(profile, "(allow network*") {
				t.Error("the profile opens every Unix socket")
			}
		})
	}
}

func TestSeatbeltStateReadsAndGitNames(t *testing.T) {
	p := testPolicy()
	p.OtherStateDir = "/other/state"
	profile, params := profileOf(t, seatbeltArgs(p))
	lines := strings.Split(profile, "\n")
	find := func(prefix, path string) int {
		t.Helper()
		for i, l := range lines {
			if !strings.HasPrefix(l, prefix) {
				continue
			}
			for _, m := range paramRef.FindAllStringSubmatch(l, -1) {
				if params[m[1]] == path {
					return i
				}
			}
		}
		t.Fatalf("no %s line for %s in %s", prefix, path, profile)
		return 0
	}
	hide, show := find("(deny file-read-data", "/state"), find("(allow file-read-data", "/state/code-git")
	if base := slices.Index(lines, "(allow file-read*)"); base < 0 || base > hide || hide > show {
		t.Errorf("reading pw's state: base %d, deny %d, allow %d, want them in that order", base, hide, show)
	}
	if find("(allow file-read-data", "/state/code-worktrees/a/repo") < hide {
		t.Error("a workspace in pw's state isn't readable")
	}
	if find("(deny file-read-data file-write*", p.OtherStateDir) < show ||
		find("(deny network-outbound (remote unix-socket", p.OtherStateDir) < find("(allow network-outbound", p.Sockets[0]) {
		t.Error("an exception reopens the other daemon's state or socket")
	}
	find("(deny file-write-unlink", "/other")
	gitNames := find("(deny file-write* (require-all (subpath", "/ws")
	if !strings.Contains(lines[gitNames], `(regex #"/\.[gG][iI][tT](/|$)")`) {
		t.Errorf("the .git name rule is %q", lines[gitNames])
	}
	link := find("(deny file-write* (literal", "/var")
	for _, l := range lines[min(gitNames, link):] {
		if strings.HasPrefix(l, "(allow file-write") {
			t.Errorf("%q follows the .git name or link denial", l)
		}
	}
}
