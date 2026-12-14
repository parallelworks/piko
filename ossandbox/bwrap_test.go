package ossandbox

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
)

// existing stats every path but those in missing.
func existing(missing ...string) func(string) (fs.FileInfo, error) {
	return func(path string) (fs.FileInfo, error) {
		if path == "" || slices.Contains(missing, path) {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}
}

// mustBwrapArgs is bwrapArgs, failing the test on an error.
func mustBwrapArgs(t *testing.T, p Policy, dir string, stat func(string) (fs.FileInfo, error)) []string {
	t.Helper()
	args, err := bwrapArgs(p, dir, 3, stat, "/bin/bash", "-c", "echo hi")
	if err != nil {
		t.Fatal(err)
	}
	return args
}

// argIndex is where s starts in joined, failing the test if it isn't there.
func argIndex(t *testing.T, joined, s string) int {
	t.Helper()
	i := strings.Index(joined, s)
	if i < 0 {
		t.Fatalf("no %q in %s", s, joined)
	}
	return i
}

func TestBwrapArgsMountOrder(t *testing.T) {
	p := testPolicy()
	p.Writable = append(p.Writable, "/state/code-worktrees/a/repo")
	p.Protected = append(p.Protected, "/ws/.mcp.json")
	args := mustBwrapArgs(t, p, "/ws", existing("/ws/.mcp.json", "/home/u/.agents"))
	joined := strings.Join(args, " ")
	order := []int{
		argIndex(t, joined, "--ro-bind / /"),
		argIndex(t, joined, "--bind /ws /ws"),
		argIndex(t, joined, "--tmpfs /state"),
		argIndex(t, joined, "--ro-bind /state/code-git /state/code-git"),
		argIndex(t, joined, "--bind /state/code-worktrees/a/repo /state/code-worktrees/a/repo --remount-ro /state"),
		argIndex(t, joined, "--ro-bind /ws/.agents /ws/.agents"),
		argIndex(t, joined, "--bind /ws/.agents/worktrees /ws/.agents/worktrees"),
		argIndex(t, joined, "--ro-bind /ws/.git /ws/.git"),
		argIndex(t, joined, "--ro-bind /ws/.agents/worktrees/w/.git /ws/.agents/worktrees/w/.git"),
		argIndex(t, joined, "--ro-bind /ws/.agents/worktrees/w/.venv/bin /ws/.agents/worktrees/w/.venv/bin"),
		argIndex(t, joined, "--seccomp 3 --chdir /ws -- /bin/bash -c"),
	}
	if !slices.IsSorted(order) {
		t.Errorf("mounts out of order: %s", joined)
	}
	for _, missing := range []string{"/ws/.mcp.json", "/home/u/.agents"} {
		if strings.Contains(joined, missing) {
			t.Errorf("%s, missing, was mounted, which bubblewrap would make on the host", missing)
		}
	}
	if strings.Contains(joined, "/home/u/.config/pw") {
		t.Errorf("%s, outside every writable folder and so read-only already, was mounted", "/home/u/.config/pw")
	}
	if args[len(args)-1] != "echo hi" {
		t.Errorf("the command isn't the last argument: %q", args)
	}
	for _, flag := range []string{"--unshare-net", "--proc /proc", "--die-with-parent", "--unshare-pid", "--unshare-ipc"} {
		if !strings.Contains(joined, flag) {
			t.Errorf("no %s", flag)
		}
	}
}

// A folder above a protected path is mounted on itself right after the mount that makes it writable, so it can't be renamed away.
func TestBwrapArgsHoldFolders(t *testing.T) {
	p := Policy{
		Writable:    []string{"/home/u"},
		Locked:      []string{"/home/u/.config/pw"},
		Protected:   []string{"/home/u/ws/.agents", "/home/u/ws/nested/.agents"},
		Unprotected: []string{"/home/u/ws/.agents/worktrees"},
		Git:         []string{"/home/u/ws/.git", "/home/u/ws/.agents/worktrees/w/.git"},
	}
	joined := strings.Join(mustBwrapArgs(t, p, "/home/u/ws", existing()), " ")
	for _, c := range []struct{ after, held, before string }{
		{"--bind /home/u /home/u", "--bind /home/u/.config /home/u/.config", "--ro-bind /home/u/.config/pw "},
		{"--bind /home/u /home/u", "--bind /home/u/ws /home/u/ws", "--ro-bind /home/u/ws/.agents "},
		{"--bind /home/u/ws /home/u/ws", "--bind /home/u/ws/nested /home/u/ws/nested", "--ro-bind /home/u/ws/nested/.agents "},
		{"--bind /home/u/ws/.agents/worktrees /home/u/ws/.agents/worktrees", "--bind /home/u/ws/.agents/worktrees/w /home/u/ws/.agents/worktrees/w", "--ro-bind /home/u/ws/.agents/worktrees/w/.git "},
	} {
		if order := []int{argIndex(t, joined, c.after), argIndex(t, joined, c.held), argIndex(t, joined, c.before)}; !slices.IsSorted(order) {
			t.Errorf("%q isn't between %q and %q: %s", c.held, c.after, c.before, joined)
		}
	}
	for _, folder := range []string{"/home/u/ws/.agents", "/home/u/ws/.agents/worktrees"} {
		if strings.Count(joined, " "+folder+" "+folder) != 1 {
			t.Errorf("%s, already a mount point, was mounted again: %s", folder, joined)
		}
	}
	if strings.Contains(joined, "--bind /home /home") {
		t.Error("a folder above every writable one was made writable")
	}
}

// pw's state directory is held like the rest: a command able to rename a folder above it could put a state of its own in its place.
func TestBwrapArgsHoldsTheStateDirectory(t *testing.T) {
	p := Policy{Writable: []string{"/home/u/.local"}, StateDir: "/home/u/.local/state/pw", OtherStateDir: "/home/u/.local/state/piko"}
	joined := strings.Join(mustBwrapArgs(t, p, "/ws", existing()), " ")
	argIndex(t, joined, "--tmpfs /home/u/.local/state/piko --remount-ro /home/u/.local/state/piko")
	if order := []int{argIndex(t, joined, "--bind /home/u/.local /home/u/.local"), argIndex(t, joined, "--bind /home/u/.local/state /home/u/.local/state"), argIndex(t, joined, "--tmpfs /home/u/.local/state/pw")}; !slices.IsSorted(order) {
		t.Errorf("the folder above pw's state isn't held: %s", joined)
	}
	joined = strings.Join(mustBwrapArgs(t, p, "/ws", existing(p.StateDir, p.OtherStateDir)), " ")
	argIndex(t, joined, "--tmpfs /home/u/.local/state/pw --remount-ro /home/u/.local/state/pw")
	argIndex(t, joined, "--tmpfs /home/u/.local/state/piko --remount-ro /home/u/.local/state/piko")
}

// A .git file a command wrote can name any folder as its git directory; mounting the host's there would bring back its /proc, over the command's own, or pw's state.
func TestBwrapArgsBringsBackNothingHidden(t *testing.T) {
	p := Policy{
		Writable: []string{"/home/u"},
		StateDir: "/home/u/.local/state/pw",
		Git:      []string{"/proc", "/dev", "/", "/home/u/.local", "/home/u/.local/state/pw", "/home/u/ws/.git"},
	}
	joined := strings.Join(mustBwrapArgs(t, p, "/home/u/ws", existing()), " ")
	for _, path := range []string{"/proc", "/dev", "/home/u/.local", "/home/u/.local/state/pw"} {
		if strings.Contains(joined, "--ro-bind "+path+" "+path+" ") {
			t.Errorf("the host's %s was mounted: %s", path, joined)
		}
	}
	if strings.Count(joined, "--ro-bind / / ") != 1 {
		t.Errorf("the host's / was mounted again, over the sandbox's /proc and /dev: %s", joined)
	}
	argIndex(t, joined, "--ro-bind /home/u/ws/.git /home/u/ws/.git")
}

// A writable root of / still holds the folders above protected paths.
func TestBwrapArgsWritableRoot(t *testing.T) {
	p := Policy{Writable: []string{"/"}, Locked: []string{"/home/u/.config/pw"}}
	joined := strings.Join(mustBwrapArgs(t, p, "/", existing()), " ")
	argIndex(t, joined, "--bind /home/u/.config /home/u/.config")
	if !within("/usr/bin/bwrap", "/") {
		t.Error("/usr/bin/bwrap isn't within /")
	}
}

func TestBwrapArgsMakesMissingFolders(t *testing.T) {
	p := Policy{
		Writable: []string{"/home/u"},
		Locked:   []string{"/home/u/.agents", "/home/u/.config/agents", "/etc/agents"},
		Dirs:     []string{"/home/u/.agents", "/etc/agents"},
	}
	joined := strings.Join(mustBwrapArgs(t, p, "/home/u", existing("/home/u/.agents", "/home/u/.config/agents", "/etc/agents")), " ")
	argIndex(t, joined, "--tmpfs /home/u/.agents --remount-ro /home/u/.agents")
	if strings.Contains(joined, "/home/u/.config/agents") {
		t.Error("a missing path not in Dirs was made")
	}
	if strings.Contains(joined, "/etc/agents") {
		t.Error("a folder outside every writable one was made, which bubblewrap can't")
	}
}

// bubblewrap makes the missing folders above a path it mounts over too; the tmpfs goes on the topmost, as a command renaming one made above it would carry the mount away.
func TestBwrapArgsMakesTheTopmostMissingFolder(t *testing.T) {
	p := Policy{
		Writable: []string{"/home/u/ws"},
		Git:      []string{"/home/u/ws/lib/sub", "/home/u/ws/lib/other"},
		Dirs:     []string{"/home/u/ws/lib/sub", "/home/u/ws/lib/other"},
	}
	joined := strings.Join(mustBwrapArgs(t, p, "/home/u/ws", existing("/home/u/ws/lib", "/home/u/ws/lib/sub", "/home/u/ws/lib/other")), " ")
	if strings.Count(joined, "--tmpfs /home/u/ws/lib --remount-ro /home/u/ws/lib ") != 1 {
		t.Errorf("the missing folders' topmost isn't made, read-only, once: %s", joined)
	}
	if strings.Contains(joined, "/home/u/ws/lib/") {
		t.Errorf("a folder under the missing lib was mounted: %s", joined)
	}

	q := Policy{Writable: []string{"/home/u"}, StateDir: "/home/u/.local/state/pw"}
	joined = strings.Join(mustBwrapArgs(t, q, "/home/u", existing("/home/u/.local/state", q.StateDir)), " ")
	argIndex(t, joined, "--tmpfs /home/u/.local/state --remount-ro /home/u/.local/state ")
	argIndex(t, joined, "--bind /home/u/.local /home/u/.local")
}

func TestBwrapArgsNetworkAndState(t *testing.T) {
	p := testPolicy()
	p.Network = true
	joined := strings.Join(mustBwrapArgs(t, p, "/ws", existing()), " ")
	if strings.Contains(joined, "--unshare-net") {
		t.Error("a policy allowing the network cut it off")
	}
	if strings.Contains(joined, "--ro-bind /proc /proc") {
		t.Error("the host's /proc was mounted over the command's own")
	}
	p.StateDir = ""
	if joined := strings.Join(mustBwrapArgs(t, p, "/ws", existing()), " "); strings.Contains(joined, "--tmpfs") {
		t.Error("no state directory still mounted a tmpfs")
	}
}

// A mount lands on where a link leads, so a link the command could replace can't be kept as it is.
func TestBwrapArgsRefusesWritableLinks(t *testing.T) {
	p := Policy{Writable: []string{"/ws"}, Locked: []string{"/home/u/.config/pw"}, Links: []string{"/ws/.git"}}
	if _, err := bwrapArgs(p, "/ws", 3, existing(), "sh", "-c", "true"); err == nil || !strings.Contains(err.Error(), "/ws/.git") {
		t.Errorf("err = %v, want a refusal naming the link", err)
	}
	p.Links = []string{"/home/u/.config/pw", "/var"}
	if _, err := bwrapArgs(p, "/ws", 3, existing(), "sh", "-c", "true"); err != nil {
		t.Errorf("a link the command can't write was refused: %v", err)
	}
	p.Writable = []string{"/home/u"}
	p.Links = []string{"/home/u/.config/pw/accounts"}
	if _, err := bwrapArgs(p, "/home/u", 3, existing(), "sh", "-c", "true"); err != nil {
		t.Errorf("a link under a locked folder was refused: %v", err)
	}
	p.Links = []string{"/home/u/.config/agents"}
	if _, err := bwrapArgs(p, "/home/u", 3, existing(), "sh", "-c", "true"); err == nil {
		t.Error("a link beside a locked folder, in a writable one, wasn't refused")
	}
}
