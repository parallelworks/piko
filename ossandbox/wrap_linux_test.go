//go:build linux

package ossandbox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type ownedInfo struct {
	mode os.FileMode
	uid  uint32
}

func (o ownedInfo) Name() string       { return "probe" }
func (o ownedInfo) Size() int64        { return 0 }
func (o ownedInfo) Mode() os.FileMode  { return o.mode }
func (o ownedInfo) ModTime() time.Time { return time.Time{} }
func (o ownedInfo) IsDir() bool        { return o.mode.IsDir() }
func (o ownedInfo) Sys() any           { return &syscall.Stat_t{Uid: o.uid} }

// Inside a user namespace that doesn't map root, as an unprivileged Apptainer container, system files look like the overflow user's: pw can't confirm bubblewrap is root's there, so it falls back rather than refusing every command.
func TestOwnerCheckUnmappedRoot(t *testing.T) {
	overflow, userns := overflowUID, inUserNamespace
	t.Cleanup(func() { overflowUID, inUserNamespace = overflow, userns })
	overflowUID = func() uint32 { return 65534 }
	for _, tc := range []struct {
		name        string
		info        ownedInfo
		namespaced  bool
		ok, unavail bool
	}{
		{"root's", ownedInfo{os.ModeDir | 0o755, 0}, false, true, false},
		{"root's but world-writable", ownedInfo{os.ModeDir | 0o777, 0}, false, false, false},
		{"another user's", ownedInfo{0o755, 1000}, true, false, false},
		{"unmapped in a user namespace", ownedInfo{os.ModeDir | 0o755, 65534}, true, false, true},
		{"unmapped link in a user namespace", ownedInfo{os.ModeSymlink | 0o777, 65534}, true, false, true},
		{"unmapped but group-writable", ownedInfo{os.ModeDir | 0o775, 65534}, true, false, false},
		{"nobody's outside a user namespace", ownedInfo{0o755, 65534}, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inUserNamespace = func() bool { return tc.namespaced }
			err := ownerCheck("/usr", tc.info)
			if (err == nil) != tc.ok || errors.Is(err, ErrUnavailable) != tc.unavail {
				t.Errorf("ownerCheck = %v; want ok %t, unavailable %t", err, tc.ok, tc.unavail)
			}
		})
	}
}

// /proc/self leads to /proc/<pid>, which this process owns and can't write, so it stands in for a system folder the overflow user seems to own.
func TestSystemProgramBehindUnmappedFolder(t *testing.T) {
	self, err := os.Stat("/proc/self")
	if err != nil {
		t.Skip(err)
	}
	owner := self.Sys().(*syscall.Stat_t).Uid
	if owner == 0 {
		t.Skip("root owns /proc/self, which already counts as root-controlled")
	}
	if proc, err := os.Lstat("/proc"); err != nil || proc.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Skip("this user namespace already hides who owns /proc")
	}
	overflow, userns := overflowUID, inUserNamespace
	t.Cleanup(func() { overflowUID, inUserNamespace = overflow, userns })
	overflowUID = func() uint32 { return owner }
	for _, namespaced := range []bool{true, false} {
		inUserNamespace = func() bool { return namespaced }
		if _, err := systemProgram("exe", "/proc/self"); err == nil || errors.Is(err, ErrUnavailable) != namespaced {
			t.Errorf("in a user namespace %t: %v", namespaced, err)
		}
	}
}

func TestLinuxSelection(t *testing.T) {
	unexpected := errors.New("unexpected probe error")
	for _, tc := range []struct {
		name                     string
		bwrap, seccomp, landlock error
		method                   Method
		err                      error
		calls                    int
	}{
		{"bwrap", nil, unexpected, unexpected, MethodBwrap, nil, 1},
		{"landlock", ErrUnavailable, nil, nil, MethodLandlock, nil, 3},
		{"seccomp", ErrUnavailable, nil, ErrUnavailable, MethodSeccomp, nil, 3},
		{"no socket filter", ErrUnavailable, ErrUnavailable, nil, "", ErrUnavailable, 2},
		{"bwrap probe error", unexpected, nil, nil, "", unexpected, 1},
		{"seccomp probe error", ErrUnavailable, unexpected, nil, "", unexpected, 2},
		{"landlock probe error", ErrUnavailable, nil, unexpected, "", unexpected, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			probe := func(err error) func() error { return func() error { calls++; return err } }
			method, err := selectLinux(t.Context(), probe(tc.bwrap), probe(tc.seccomp), probe(tc.landlock))
			if method != tc.method || !errors.Is(err, tc.err) || calls != tc.calls {
				t.Errorf("selected %s, error %v in %d probes", method, err, calls)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Available(ctx); !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnavailable) {
		t.Fatalf("canceled availability: %v", err)
	}
}

// pw never opens a sandboxed command's network, so a bubblewrap the host keeps from making one is unavailable, and the next tier is tried.
func TestBwrapNeedsANetworkOfItsOwn(t *testing.T) {
	exit := func(code string) error { return exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit "+code).Run() }
	refused, crashed := exit("1"), exit("2")
	for _, tc := range []struct {
		name                    string
		withNetwork, without    error
		msg                     string
		unavailable, triedTwice bool
	}{
		{"works", nil, nil, "", false, false},
		{"no user namespaces", refused, nil, "bwrap: No permissions to create a new namespace, likely because the kernel does not allow non-privileged user namespaces.", true, false},
		{"no user namespaces, older bubblewrap", refused, nil, "bwrap: No permissions to creating new namespace, likely because the kernel does not allow non-privileged user namespaces.", true, false},
		{"no network namespace", refused, nil, "bwrap: Creating new namespace failed: No space left on device", true, true},
		{"user namespaces limited to 0", refused, refused, "bwrap: Creating new namespace failed: No space left on device", true, true},
		{"user namespaces limited to 0, bubblewrap 0.8+", refused, refused, "bwrap: Creating new namespace failed: nesting depth or /proc/sys/user/max_*_namespaces exceeded (ENOSPC)", true, true},
		{"SELinux refuses user namespaces", refused, refused, "bwrap: Creating new namespace failed: Permission denied", true, true},
		{"container masks /proc", refused, refused, "bwrap: Can't mount proc on /newroot/proc: Operation not permitted", true, true},
		{"container masks /proc, newer bubblewrap", refused, refused, "bwrap: Can't mount proc on /proc: Operation not permitted", true, true},
		{"fails either way", refused, refused, "bwrap: Can't find source path /usr/lib/missing: No such file or directory", false, true},
		{"not bubblewrap's refusal", crashed, nil, "", false, false},
		{"didn't start", errors.New("fork/exec: resource temporarily unavailable"), nil, "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tried []bool
			err := bwrapUsable(t.Context(), func(ownNetwork bool) (string, error) {
				tried = append(tried, ownNetwork)
				if ownNetwork {
					return tc.msg, tc.withNetwork
				}
				return "", tc.without
			})
			if errors.Is(err, ErrUnavailable) != tc.unavailable || (err == nil) != (tc.withNetwork == nil) || (len(tried) == 2) != tc.triedTwice {
				t.Errorf("err = %v after trying with a network of its own %v", err, tried)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := bwrapUsable(ctx, func(bool) (string, error) { return "", refused }); !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnavailable) {
		t.Errorf("canceled probe: %v", err)
	}
}

func TestLaunchRecordKeepsBytes(t *testing.T) {
	r := launchRecord{Method: MethodLandlock, Shell: "sh", Command: "echo \xff", Dir: "/tmp/caf\xe9", Writable: []string{"/tmp/caf\xe9"}, Env: []string{"NAME=caf\xe9"}}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var got launchRecord
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, r) {
		t.Fatalf("round trip = %q, want %q", got, r)
	}
}

func TestProbeDoesNotSearchPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "program"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if _, err := systemProgram("program", "/missing-system-dir"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := systemProgram("program", dir); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("non-system candidate: %v", err)
	}
	for _, msg := range []string{"bwrap: failed to install seccomp: Permission denied", "bwrap: out of memory", "bwrap: execvp /bin/true: Operation not permitted"} {
		if bwrapNamespaceUnavailable(msg) {
			t.Fatalf("unknown error accepted: %s", msg)
		}
	}
}

func TestPinnedPartialRefusals(t *testing.T) {
	for _, m := range []Method{MethodLandlock, MethodSeccomp} {
		for _, p := range []Policy{{Network: true}, {Sockets: []string{"socket"}}} {
			if _, err := WrapMethod(t.Context(), m, p, "/bin/sh", ":", "/"); err == nil || errors.Is(err, ErrUnavailable) {
				t.Fatalf("%s policy: %v", m, err)
			}
		}
	}
	if _, err := WrapMethod(t.Context(), "unknown", Policy{}, "/bin/sh", ":", "/"); err == nil || errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestPrivateLaunch(t *testing.T) {
	for _, m := range []Method{MethodLandlock, MethodSeccomp} {
		t.Run(string(m), func(t *testing.T) {
			if err := hostCapability(probeNetworkSeccomp()); errors.Is(err, ErrUnavailable) {
				t.Skip(err)
			} else if err != nil {
				t.Fatal(err)
			}
			if m == MethodLandlock {
				if _, err := landlockABI(); errors.Is(hostCapability(err), ErrUnavailable) {
					t.Skip(err)
				} else if err != nil {
					t.Fatal(err)
				}
			}
			dir := t.TempDir()
			cache := filepath.Join(dir, "cache")
			if err := os.Mkdir(cache, 0o700); err != nil {
				t.Fatal(err)
			}
			p := Policy{Writable: []string{dir, cache}, Env: map[string]string{"GOCACHE": cache}}
			c, err := WrapMethod(t.Context(), m, p, "sh", `: >/dev/null && printf '%s' "$PW_SANDBOX:$PW_SANDBOX_NETWORK_DISABLED" > "$GOCACHE/result" && cat "$GOCACHE/result"`, dir)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			cmd := exec.CommandContext(t.Context(), c.Argv[0], c.Argv[1:]...)
			cmd.Dir, cmd.Env, cmd.ExtraFiles = dir, []string{"PATH=/bin:/usr/bin", "TARGET_ONLY=hello"}, c.Files
			for k, v := range p.Environ(m) {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			if err := c.Prepare(cmd); err != nil {
				t.Fatal(err)
			}
			if cmd.Path != "/proc/self/exe" || cmd.Dir != "/" || !slices.Equal(cmd.Env, launcherEnv()) || len(cmd.ExtraFiles) != 1 || strings.Contains(strings.Join(cmd.Args, " "), "TARGET_ONLY") {
				t.Fatal("unexpected helper environment or descriptors")
			}
			if seals, err := unix.FcntlInt(c.Files[0].Fd(), unix.F_GET_SEALS, 0); err != nil || seals&launchSeals != launchSeals {
				t.Fatalf("launch seals %v, %v", seals, err)
			}
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != string(m)+":1" {
				t.Fatalf("workspace command: %q, %v", out, err)
			}
		})
	}
}

func TestLinuxSandboxBuild(t *testing.T) {
	method := requireSandbox(t)
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go isn't installed")
	}
	workspace, cache, tmp := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "example.go"), []byte("package example\nconst Value = 42\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := Policy{Writable: []string{workspace, cache, tmp}, Env: map[string]string{
		"GOCACHE": cache, "TMPDIR": tmp, "GOPROXY": "off", "GOENV": "off", "GO111MODULE": "off", "GOTOOLCHAIN": "local", "BUILD_GO": goBin,
	}}
	ok, output := run(t, p, workspace, `"$BUILD_GO" build -o example.a example.go`)
	if !ok {
		t.Fatalf("%s build: %s", method, output)
	}
	if info, err := os.Stat(filepath.Join(workspace, "example.a")); err != nil || info.Size() == 0 {
		t.Fatalf("no build output: %v", err)
	}
}

func TestIncompleteLaunch(t *testing.T) {
	dir := t.TempDir()
	const marker = "ran"
	notDir := filepath.Join(dir, "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := WrapMethod(t.Context(), MethodLandlock, Policy{Writable: []string{notDir}}, "/bin/sh", "touch "+marker, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	newCmd := func() *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), c.Argv[0], c.Argv[1:]...)
		cmd.Dir = dir
		return cmd
	}
	if err := newCmd().Run(); err == nil {
		t.Fatal("unprepared command ran")
	}
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	socket := os.NewFile(uintptr(pair[0]), "socket")
	defer socket.Close()
	defer unix.Close(pair[1])
	namespace, err := os.Open("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	defer namespace.Close()
	for name, f := range map[string]*os.File{"socket": socket, "namespace": namespace} {
		for i := range 3 {
			cmd := newCmd()
			switch i {
			case 0:
				cmd.Stdin = f
			case 1:
				cmd.Stdout = f
			case 2:
				cmd.Stderr = f
			}
			if err := c.Prepare(cmd); err == nil {
				t.Fatalf("accepted a %s as descriptor %d", name, i)
			}
		}
	}
	cmd := newCmd()
	cmd.ExtraFiles = []*os.File{namespace}
	if err := c.Prepare(cmd); err == nil {
		t.Fatal("accepted an extra descriptor")
	}
	cmd = newCmd()
	if err := c.Prepare(cmd); err != nil {
		t.Fatal(err)
	}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "sandbox refused launch:") {
		t.Fatalf("writable root that isn't a folder: %v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, marker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("payload marker: %v", err)
	}
}

func TestRedirectedLaunch(t *testing.T) {
	if err := hostCapability(probeNetworkSeccomp()); errors.Is(err, ErrUnavailable) {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in"), filepath.Join(dir, "out")
	if err := os.WriteFile(in, []byte("redirected"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	c, err := WrapMethod(t.Context(), MethodSeccomp, Policy{}, "/bin/sh", "cat", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cmd := exec.CommandContext(t.Context(), c.Argv[0], c.Argv[1:]...)
	cmd.Dir, cmd.Env, cmd.ExtraFiles = dir, []string{"PATH=/bin:/usr/bin"}, c.Files
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stdout
	if err := c.Prepare(cmd); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(out); err != nil || string(data) != "redirected" {
		t.Fatalf("redirected output: %q, %v", data, err)
	}
}
