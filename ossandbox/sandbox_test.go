//go:build darwin || linux

package ossandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
)

// TestMain runs the test binary as a helper inside the sandbox when asked to, so the checks need no python or nc.
func TestMain(m *testing.M) {
	DispatchHelper()
	if len(os.Args) > 2 && os.Args[1] == "ossandbox-helper" {
		os.Exit(helper(os.Args[2], os.Args[3:]))
	}
	os.Exit(m.Run())
}

func helper(name string, args []string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dial := func(network, address string) error {
		c, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err == nil {
			c.Close()
		}
		return err
	}
	var err error
	switch name {
	case "dial-tcp":
		err = dial("tcp", args[0])
	case "dial-unix":
		err = dial("unix", args[0])
	case "open":
		var f *os.File
		if f, err = os.OpenFile(args[0], os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0); err == nil {
			f.Close()
		}
	case "socketpair":
		var fds [2]int
		if fds, err = syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0); err == nil {
			_ = syscall.Close(fds[0])
			_ = syscall.Close(fds[1])
		}
	case "loopback":
		// A server and client both inside the sandbox, as a test's httptest server is.
		var l net.Listener
		if l, err = (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0"); err == nil {
			defer l.Close()
			go func() {
				if c, err := l.Accept(); err == nil {
					c.Close()
				}
			}()
			err = dial("tcp", l.Addr().String())
		}
	default:
		err = fmt.Errorf("no helper %s", name)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// sandboxTree is a scratch tree shaped like a workspace, pw's state directory and the user's settings.
type sandboxTree struct {
	root, ws, state, config, outside string
}

func newSandboxTree(t *testing.T) sandboxTree {
	t.Helper()
	return newSandboxTreeIn(t, t.TempDir())
}

// shortTempDir is a scratch folder under /tmp, short enough to hold a Unix socket, which macOS's temp path isn't.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "pwsb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func newSandboxTreeIn(t *testing.T, dir string) sandboxTree {
	t.Helper()
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	tr := sandboxTree{root: root, ws: filepath.Join(root, "ws"), state: filepath.Join(root, "state"), config: filepath.Join(root, "config", "pw"), outside: filepath.Join(root, "outside")}
	for _, dir := range []string{tr.ws + "/.agents/worktrees/w", tr.ws + "/nested/.agents", tr.ws + "/.git/hooks", tr.ws + "/.git/objects", tr.state + "/code-git", tr.state + "/code-worktrees/a/repo", tr.config, tr.outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range map[string]string{
		tr.ws + "/.git/config":                "[core]\n",
		tr.ws + "/.agents/worktrees/w/.git":   "gitdir: x",
		tr.state + "/code-hooks-trust.json":   "{}",
		tr.state + "/code-git/switch-off-x":   "[core]\n",
		tr.config + "/code.json":              "{}",
		tr.config + "/credentials":            "old",
		tr.ws + "/.agents/settings.json":      "{}",
		tr.state + "/code-worktrees/a/repo/f": "",
	} {
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return tr
}

func (tr sandboxTree) policy() Policy {
	return Policy{
		Writable:      []string{tr.ws},
		Locked:        []string{tr.config},
		Protected:     []string{tr.ws + "/.agents", tr.ws + "/nested/.agents"},
		Unprotected:   []string{tr.ws + "/.agents/worktrees"},
		Git:           []string{tr.ws + "/.git", tr.ws + "/.agents/worktrees/w/.git"},
		StateDir:      tr.state,
		StateReadable: []string{tr.state + "/code-git"},
		Localhost:     true,
	}
}

// command is the sandboxed process running bash -c command under p in dir.
func command(t *testing.T, p Policy, dir, command string) *exec.Cmd {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash isn't installed")
	}
	sandboxed, err := Wrap(t.Context(), p, bash, command, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sandboxed.Close)
	cmd := exec.CommandContext(t.Context(), sandboxed.Argv[0], sandboxed.Argv[1:]...)
	cmd.Dir = dir
	cmd.ExtraFiles = sandboxed.Files
	cmd.Env = os.Environ()
	for k, v := range p.Environ(sandboxed.Method) {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if err := sandboxed.Prepare(cmd); err != nil {
		t.Fatal(err)
	}
	return cmd
}

// run runs command under p in dir and reports whether it succeeded, with its output.
func run(t *testing.T, p Policy, dir, cmd string) (bool, string) {
	t.Helper()
	out, err := command(t, p, dir, cmd).CombinedOutput()
	return err == nil, string(out)
}

func requireSandbox(t *testing.T) Method {
	t.Helper()
	m, err := Available(t.Context())
	if errors.Is(err, ErrUnavailable) {
		t.Skipf("no OS sandbox here: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func requireMountOrSeatbelt(t *testing.T) Method {
	t.Helper()
	m := requireSandbox(t)
	if m != MethodSeatbelt && m != MethodBwrap {
		t.Skipf("%s does not enforce the policy tested here", m)
	}
	return m
}

func TestSandboxConfinesWrites(t *testing.T) {
	requireMountOrSeatbelt(t)
	tr := newSandboxTree(t)
	p := tr.policy()
	for _, c := range []struct {
		name, command string
		allowed       bool
	}{
		{"the workspace", "echo x > a.txt", true},
		{"the repository's objects", "echo x > .git/objects/o", false},
		{"the repository's index", "echo x > .git/index", false},
		{"a commondir", "echo /tmp > .git/commondir", false},
		{"outside", "echo x > " + tr.outside + "/f", false},
		{"config inside the workspace", "echo x > .agents/settings.json", false},
		{"a worktree under config", "mkdir -p .agents/worktrees/n && echo x > .agents/worktrees/n/f && echo x > .agents/worktrees/w/f", true},
		{"a worktree's .git", "echo gitdir: /tmp > .agents/worktrees/w/.git", false},
		{"a worktree renamed away", "mv .agents/worktrees/w .agents/worktrees/w2", false},
		{"a repository's hook", "echo x > .git/hooks/pre-commit", false},
		{"a repository's config", "echo x >> .git/config", false},
		{"config renamed away", "mv .agents agents-old", false},
		{"a folder above config renamed away", "mv nested nested2", false},
		{"the user's settings", "echo x > " + tr.config + "/code.json", false},
		{"pw's state", "echo x > " + tr.state + "/code-hooks-trust.json", false},
		{"a symlink to a hook", "ln -s .git/hooks/pre-push link && echo x > link", false},
		{"a hard link to config", "ln .git/config hl && echo x >> hl", false},
		{"stderr", "echo x > /dev/stderr", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if ok, out := run(t, p, tr.ws, c.command); ok != c.allowed {
				t.Fatalf("%s: ran=%v, want %v: %s", c.command, ok, c.allowed, out)
			}
		})
	}
	t.Run("the protected files stay as they were", func(t *testing.T) {
		for path, want := range map[string]string{tr.config + "/code.json": "{}", tr.state + "/code-hooks-trust.json": "{}", tr.ws + "/.agents/settings.json": "{}", tr.ws + "/.git/config": "[core]\n", tr.ws + "/.agents/worktrees/w/.git": "gitdir: x"} {
			if got, _ := os.ReadFile(path); string(got) != want {
				t.Errorf("%s = %q", path, got)
			}
		}
		for _, path := range []string{tr.ws + "/nested/.agents", tr.ws + "/.git/commondir", tr.ws + "/.git/hooks/pre-commit"} {
			_, err := os.Stat(path)
			if exists := err == nil; exists != (path == tr.ws+"/nested/.agents") {
				t.Errorf("%s exists=%v", path, exists)
			}
		}
	})
	t.Run("reads stay open but for pw's state", func(t *testing.T) {
		if ok, out := run(t, p, tr.ws, "cat "+tr.config+"/code.json "+tr.state+"/code-git/switch-off-x"); !ok {
			t.Fatal(out)
		}
		if ok, out := run(t, p, tr.ws, "cat "+tr.state+"/code-hooks-trust.json"); ok {
			t.Fatalf("read pw's state, where it keeps session tokens: %s", out)
		}
	})
	t.Run("a workspace holding the user's settings", func(t *testing.T) {
		q := p
		q.Writable = []string{tr.root}
		agents := tr.root + "/agents"
		q.Locked = append(q.Locked, agents)
		q.Dirs = []string{agents}
		if ok, out := run(t, q, tr.root, "mkdir -p "+agents+"/skills"); ok {
			t.Errorf("made the user's missing configuration folder's contents: %s", out)
		}
		for _, path := range []string{tr.config + "/code.json", tr.state + "/code-hooks-trust.json"} {
			if ok, out := run(t, q, tr.root, "echo x > "+path); ok {
				t.Errorf("wrote %s from a workspace holding it: %s", path, out)
			}
		}
		if ok, out := run(t, q, tr.root, "echo x > "+tr.outside+"/f"); !ok {
			t.Errorf("the rest of the workspace wasn't writable: %s", out)
		}
	})
	t.Run("a workspace in pw's state", func(t *testing.T) {
		ws := tr.state + "/code-worktrees/a/repo"
		q := p
		q.Writable, q.Unlocked = []string{ws}, []string{ws}
		if ok, out := run(t, q, ws, "echo x > f && echo x > "+tr.state+"/code-hooks-trust.json"); ok {
			t.Fatalf("wrote pw's state from a workspace inside it: %s", out)
		}
		if got, _ := os.ReadFile(ws + "/f"); string(got) != "x\n" {
			t.Fatalf("the workspace in pw's state wasn't writable: %q", got)
		}
		if ok, out := run(t, q, ws, "cat f"); !ok {
			t.Fatalf("the workspace in pw's state wasn't readable: %s", out)
		}
	})
}

// The sign-in names the server every later pw sends its token to, and pw upgrade downloads from, so no sandboxed command replaces it, nor the locks pw takes renewing it.
func TestSandboxCredentials(t *testing.T) {
	requireMountOrSeatbelt(t)
	tr := newSandboxTree(t)
	cred := tr.config + "/credentials"
	for _, command := range []string{
		"echo new > " + cred,
		"echo new > " + cred + ".tmp.ABC && mv " + cred + ".tmp.ABC " + cred,
		"rm -f " + cred + " && mkfifo " + cred,
	} {
		if ok, _ := run(t, tr.policy(), tr.ws, command); ok {
			t.Errorf("%s: ran", command)
		}
	}
	if got, _ := os.ReadFile(cred); string(got) != "old" {
		t.Errorf("credentials = %q", got)
	}
}

// serve accepts and closes connections on l until the test ends.
func serve(t *testing.T, l net.Listener) {
	t.Helper()
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
}

func TestSandboxNetwork(t *testing.T) {
	method := requireSandbox(t)
	tr := newSandboxTree(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serve(t, l)
	p := tr.policy()
	if ok, out := run(t, p, tr.ws, self+" ossandbox-helper loopback"); ok != (method == MethodBwrap || method == MethodSeatbelt) {
		t.Errorf("unexpected loopback result for %s: %v: %s", method, ok, out)
	}
	p.Localhost = false
	if ok, _ := run(t, p, tr.ws, self+" ossandbox-helper dial-tcp "+l.Addr().String()); ok {
		t.Error("reached a host listener with networking off")
	}
}

func TestSandboxHidesStateSockets(t *testing.T) {
	method := requireMountOrSeatbelt(t)
	tr := newSandboxTreeIn(t, shortTempDir(t))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(tr.state, "code-x.sock")
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	serve(t, l)
	p := tr.policy()
	p.Network = true
	if method == MethodSeatbelt {
		p.Sockets = []string{socket}
	}
	if ok, _ := run(t, p, tr.ws, self+" ossandbox-helper dial-unix "+socket); ok {
		t.Fatal("reached a socket in pw's state directory")
	}
}

// A Unix socket such as the session bus or a tmux server would run a program outside the sandbox.
func TestSandboxUnixSockets(t *testing.T) {
	method := requireSandbox(t)
	tr := newSandboxTreeIn(t, shortTempDir(t))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(tr.outside, "bus.sock")
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	serve(t, l)
	p := tr.policy()
	if ok, _ := run(t, p, tr.ws, self+" ossandbox-helper dial-unix "+socket); ok {
		t.Error("reached a Unix socket outside the sandbox")
	}
	if ok, out := run(t, p, tr.ws, self+" ossandbox-helper socketpair"); !ok {
		t.Errorf("a stream socket pair was refused under %s: %s", method, out)
	}
	if method == MethodSeatbelt {
		p.Sockets = []string{socket}
		if ok, out := run(t, p, tr.ws, self+" ossandbox-helper dial-unix "+socket); !ok {
			t.Errorf("a socket the policy lists was refused: %s", out)
		}
	} else if _, err := Wrap(t.Context(), Policy{Sockets: []string{socket}}, "sh", "true", tr.ws); err == nil {
		t.Error("bubblewrap took a policy opening one socket, which it can't")
	}
}

// A command and everything it left running stop with its process group.
func TestSandboxKilledWithItsGroup(t *testing.T) {
	requireSandbox(t)
	tr := newSandboxTree(t)
	started, survived := filepath.Join(tr.ws, "started"), filepath.Join(tr.ws, "survived")
	cmd := command(t, tr.policy(), tr.ws, "(sleep 1; echo x > survived) & echo x > started; sleep 30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	testwait.For(t, "the sandboxed command to start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	testwait.Never(t, 3*time.Second, "a backgrounded child writing after its process group was killed", func() bool {
		_, err := os.Stat(survived)
		return !errors.Is(err, os.ErrNotExist)
	})
}

func TestSandboxEnvironment(t *testing.T) {
	method := requireSandbox(t)
	tr := newSandboxTree(t)
	p := tr.policy()
	p.Env = map[string]string{"GOCACHE": tr.ws + "/cache"}
	ok, out := run(t, p, tr.ws, `echo "$PW_SANDBOX $PW_SANDBOX_NETWORK_DISABLED $GOCACHE"`)
	if want := fmt.Sprintf("%s 1 %s/cache", method, tr.ws); !ok || strings.TrimSpace(out) != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

// Seatbelt keeps every .git in a NoGit folder read-only by name, existing or not, and a link on the way to a protected path as it is; bubblewrap refuses a link it would leave writable.
func TestSandboxGitNamesAndLinks(t *testing.T) {
	method := requireMountOrSeatbelt(t)
	tr := newSandboxTree(t)
	mcp := tr.outside + "/mcp.json"
	if err := os.WriteFile(mcp, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mcp, tr.ws+"/.mcp.json"); err != nil {
		t.Fatal(err)
	}
	p := tr.policy()
	p.NoGit = []string{tr.ws}
	p.Protected = append(p.Protected, mcp)
	p.Links = []string{tr.ws + "/.mcp.json"}
	if method == MethodBwrap {
		if _, err := Wrap(t.Context(), p, "sh", "true", tr.ws); err == nil {
			t.Fatal("bubblewrap took a link in the workspace it can't keep as it is")
		}
		return
	}
	for _, c := range []struct {
		command string
		allowed bool
	}{
		{"mkdir -p sub/.git/hooks", false},
		{"mkdir -p sub/.GIT && echo x > sub/.GIT/config", false},
		{"git init -q newrepo", false},
		{"echo x > .gitignore && mkdir -p .github && echo x > .github/ci", true},
		{"rm .mcp.json", false},
		{"mv .mcp.json m && echo '{}' > .mcp.json", false},
		{"echo x > .mcp.json", false},
	} {
		if ok, out := run(t, p, tr.ws, c.command); ok != c.allowed {
			t.Errorf("%s: ran=%v, want %v: %s", c.command, ok, c.allowed, out)
		}
	}
	if target, err := os.Readlink(tr.ws + "/.mcp.json"); err != nil || target != mcp {
		t.Errorf(".mcp.json leads to %q, %v", target, err)
	}
	// A folder holding only a link, such as the workspace as spelled, can't be renamed away to leave another link in its place.
	hold := tr.outside + "/hold"
	if err := os.MkdirAll(hold, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tr.ws, hold+"/ws"); err != nil {
		t.Fatal(err)
	}
	p.Writable = append(p.Writable, tr.outside)
	p.Links = append(p.Links, hold+"/ws")
	if ok, out := run(t, p, tr.outside, "mv hold hold2"); ok {
		t.Errorf("renamed the folder holding a link: %s", out)
	}
	if ok, out := run(t, p, tr.outside, "echo x > f"); !ok {
		t.Errorf("the folder beside it wasn't writable: %s", out)
	}
	for _, path := range []string{tr.ws + "/sub/.git", tr.ws + "/sub/.GIT", tr.ws + "/newrepo/.git"} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("%s was made", path)
		}
	}
}
