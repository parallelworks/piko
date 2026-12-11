//go:build darwin

package ossandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// The macOS checks below run the test binary inside the sandbox with these helpers.
func init() {
	if len(os.Args) > 2 && os.Args[1] == "ossandbox-darwin-helper" {
		os.Exit(darwinHelper(os.Args[2], os.Args[3:]))
	}
}

func darwinHelper(name string, args []string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var err error
	switch name {
	case "open":
		flag := os.O_RDONLY
		if args[1] == "w" {
			flag = os.O_WRONLY
		}
		var f *os.File
		if f, err = os.OpenFile(args[0], flag|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0); err == nil {
			f.Close()
		}
	case "openpty":
		err = ownPTY()
	case "sti":
		err = unix.IoctlSetPointerInt(0, unix.TIOCSTI, '#')
	case "send-udp":
		var c net.Conn
		if c, err = (&net.Dialer{}).DialContext(ctx, "udp", args[0]); err == nil {
			_, err = c.Write([]byte("x"))
			c.Close()
		}
	case "resolve":
		_, err = net.DefaultResolver.LookupHost(ctx, args[0])
	case "fcntl":
		err = fcntlOn(args)
	case "fcntls":
		err = ordinaryFcntls(args[0])
	default:
		err = fmt.Errorf("no helper %s", name)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// ownPTY allocates a pseudo-terminal, opens its terminal device by path and passes a line through it.
func ownPTY() error {
	ptmx, tty, err := pty.Open()
	if err != nil {
		return err
	}
	defer ptmx.Close()
	defer tty.Close()
	if _, err := ptmx.Write([]byte("x\n")); err != nil {
		return err
	}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(tty, buf); err != nil {
		return err
	}
	fmt.Println(tty.Name(), strconv.Quote(string(buf)))
	return nil
}

// fcntlOn runs fcntl command args[0] on a read-only descriptor of args[1], with a read-write descriptor of args[2], if given, as its argument.
func fcntlOn(args []string) error {
	cmd, err := strconv.Atoi(args[0])
	if err != nil {
		return err
	}
	f, err := os.Open(args[1])
	if err != nil {
		return err
	}
	defer f.Close()
	arg := 0
	if len(args) > 2 {
		g, err := os.OpenFile(args[2], os.O_RDWR, 0)
		if err != nil {
			return err
		}
		defer g.Close()
		arg = int(g.Fd())
	}
	_, err = unix.FcntlInt(f.Fd(), cmd, arg)
	return err
}

func ordinaryFcntls(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0); err != nil {
		return fmt.Errorf("F_GETFL: %w", err)
	}
	if _, err := unix.FcntlInt(f.Fd(), unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
		return fmt.Errorf("F_SETFD: %w", err)
	}
	if err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}); err != nil {
		return fmt.Errorf("F_SETLK: %w", err)
	}
	if err := preallocate(f, 1<<16); err != nil {
		return fmt.Errorf("F_PREALLOCATE: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("F_FULLFSYNC: %w", err)
	}
	return nil
}

func preallocate(f *os.File, n int64) error {
	return unix.FcntlFstore(f.Fd(), unix.F_PREALLOCATE, &unix.Fstore_t{Flags: unix.F_ALLOCATEALL, Posmode: unix.F_PEOFPOSMODE, Length: n})
}

func testBinary(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

// refused runs command under p and fails the test unless it fails with the sandbox's EPERM.
func refused(t *testing.T, p Policy, dir, command string) {
	t.Helper()
	ok, out := run(t, p, dir, command)
	if ok || !strings.Contains(out, "operation not permitted") {
		t.Errorf("%s: ran=%v, want it refused by the sandbox: %s", command, ok, out)
	}
}

func allowed(t *testing.T, p Policy, dir, command string) string {
	t.Helper()
	ok, out := run(t, p, dir, command)
	if !ok {
		t.Errorf("%s was refused: %s", command, out)
	}
	return out
}

// A command can't open a terminal it neither inherited nor allocated, but can use its own.
func TestSeatbeltTerminals(t *testing.T) {
	requireSeatbelt(t)
	tr := newSandboxTree(t)
	p := tr.policy()
	helper := testBinary(t) + " ossandbox-darwin-helper"

	t.Run("another window's terminal", func(t *testing.T) {
		// Allocated out here, standing in for another Terminal window.
		ptmx, tty, err := pty.Open()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ptmx.Close(); tty.Close() })
		refused(t, p, tr.ws, helper+" open "+tty.Name()+" r")
		refused(t, p, tr.ws, helper+" open "+tty.Name()+" w")
		if _, err := ptmx.Write([]byte("typed-in-another-window\n")); err != nil {
			t.Fatal(err)
		}
		if ok, out := run(t, p, tr.ws, `IFS= read -r line < "`+tty.Name()+`" && echo "read: $line"`); ok || strings.Contains(out, "typed") {
			t.Errorf("read another terminal's input: ran=%v: %s", ok, out)
		}
		line := make(chan string, 1)
		go func() {
			s, _ := bufio.NewReader(tty).ReadString('\n')
			line <- s
		}()
		select {
		case s := <-line:
			if s != "typed-in-another-window\n" {
				t.Errorf("the terminal's own reader got %q", s)
			}
		case <-time.After(5 * time.Second):
			t.Error("the line typed into the terminal is gone")
		}
		allowed(t, p, tr.ws, "test -e "+tty.Name()+" && ls -l /dev >/dev/null")
	})

	t.Run("the console", func(t *testing.T) {
		if _, err := os.Stat("/dev/console"); err != nil {
			t.Skip(err)
		}
		refused(t, p, tr.ws, helper+" open /dev/console r")
		refused(t, p, tr.ws, helper+" open /dev/console w")
	})

	t.Run("a pseudo-terminal it allocates", func(t *testing.T) {
		if out := allowed(t, p, tr.ws, helper+" openpty"); !strings.Contains(out, `"x\n"`) {
			t.Errorf("the new terminal passed no line: %s", out)
		}
		if _, err := exec.LookPath("script"); err == nil {
			allowed(t, p, tr.ws, "script -q /dev/null /usr/bin/true")
		}
	})

	t.Run("its own terminal", func(t *testing.T) {
		ptmx, tty, err := pty.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer ptmx.Close()
		cmd := command(t, p, tr.ws, "stty size </dev/tty && echo ok >/dev/tty && stty -g && "+helper+" sti; echo sti=$?")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		tty.Close()
		out, _ := io.ReadAll(ptmx)
		_ = cmd.Wait()
		for _, want := range []string{"ok\r\n", "gfmt1:", "sti=1"} {
			if !strings.Contains(string(out), want) {
				t.Errorf("no %q from a command on its own terminal: %s", want, out)
			}
		}
		if strings.Contains(string(out), "#") {
			t.Errorf("pushed input into its terminal: %s", out)
		}
	})
}

// dacAllows reports whether the file's own permissions let this user open it.
func dacAllows(t *testing.T, path string, write bool) bool {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	bit := uint32(4)
	if write {
		bit = 2
	}
	mode := uint32(fi.Mode().Perm())
	if int(st.Uid) == os.Getuid() {
		return mode&(bit<<6) != 0
	}
	groups, _ := os.Getgroups()
	for _, g := range append(groups, os.Getgid()) {
		if uint32(g) == st.Gid {
			return mode&(bit<<3) != 0
		}
	}
	return mode&bit != 0
}

// Devices carry other programs' data: a command opens only the few it needs.
func TestSeatbeltDevices(t *testing.T) {
	requireSeatbelt(t)
	tr := newSandboxTree(t)
	p := tr.policy()
	helper := testBinary(t) + " ossandbox-darwin-helper"
	for _, c := range []struct{ path, modes string }{
		{"/dev/null", "rw"}, {"/dev/zero", "r"}, {"/dev/random", "r"}, {"/dev/urandom", "r"}, {"/dev/ptmx", "rw"}, {"/dev/fd/1", "w"},
	} {
		for _, m := range c.modes {
			allowed(t, p, tr.ws, helper+" open "+c.path+" "+string(m))
		}
	}
	devices := []string{"/dev/zero", "/dev/disk0", "/dev/rdisk0", "/dev/bpf0", "/dev/auditsessions", "/dev/aes_0", "/dev/fsevents", "/dev/dtracehelper", "/dev/autofs_nowait", "/dev/klog"}
	for _, pattern := range []string{"/dev/cu.*", "/dev/tty.*", "/dev/uart.*"} {
		matches, _ := filepath.Glob(pattern)
		devices = append(devices, matches...)
	}
	for _, dev := range devices {
		if _, err := os.Stat(dev); err != nil {
			continue
		}
		for _, m := range []string{"r", "w"} {
			if dev == "/dev/zero" && m == "r" {
				continue
			}
			ok, out := run(t, p, tr.ws, helper+" open "+dev+" "+m)
			if ok || (dacAllows(t, dev, m == "w") && !strings.Contains(out, "operation not permitted")) {
				t.Errorf("opening %s for %s: ran=%v: %s", dev, m, ok, out)
			}
		}
	}
}

// A command sees its own processes, never another's open files, nor signals it.
func TestSeatbeltOtherProcesses(t *testing.T) {
	requireSeatbelt(t)
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		t.Skip(err)
	}
	tr := newSandboxTree(t)
	p := tr.policy()
	other := command(t, p, tr.ws, "exec sleep 30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	for _, pid := range []int{os.Getpid(), other.Process.Pid} {
		if out := allowed(t, p, tr.ws, fmt.Sprintf("%s -p %d 2>/dev/null | wc -l", lsof, pid)); strings.TrimSpace(out) != "0" {
			t.Errorf("listed process %d's open files: %s lines", pid, strings.TrimSpace(out))
		}
		if ok, out := run(t, p, tr.ws, fmt.Sprintf("kill -0 %d", pid)); ok {
			t.Errorf("signalled process %d: %s", pid, out)
		}
	}
	allowed(t, p, tr.ws, lsof+` -p $$ | grep -q . && sleep 2 & `+lsof+` -p $! | grep -q .`)
}

// The system services a command may reach read what it needs, and none acts for it outside the sandbox.
func TestSeatbeltServices(t *testing.T) {
	requireSeatbelt(t)
	tr := newSandboxTree(t)
	p := tr.policy()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if out := allowed(t, p, tr.ws, "id -un"); strings.TrimSpace(out) != me.Username {
		t.Errorf("id -un = %q, want %q", out, me.Username)
	}
	allowed(t, p, tr.ws, "defaults read -g >/dev/null")
	domain := fmt.Sprintf("com.parallelworks.pwtest-%d", os.Getpid())
	plist := filepath.Join(me.HomeDir, "Library", "Preferences", domain+".plist")
	if ok, out := run(t, p, tr.ws, "defaults write "+domain+" k v"); ok {
		t.Errorf("wrote the user's preferences: %s", out)
	}
	if _, err := os.Stat(plist); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s was written: %v", plist, err)
		_ = exec.CommandContext(t.Context(), "defaults", "delete", domain).Run()
	}
	for _, c := range []string{
		"/usr/bin/pbpaste",
		"/bin/launchctl list",
		"/usr/bin/security list-keychains",
		`/usr/bin/osascript -e 'tell application "Finder" to count windows'`,
	} {
		if _, err := os.Stat(strings.Fields(c)[0]); err != nil {
			continue
		}
		if ok, out := run(t, p, tr.ws, c+" >/dev/null"); ok {
			t.Errorf("%s ran: %s", c, out)
		}
	}
}

// With loopback only, the host's loopback listeners are reachable and nothing else.
func TestSeatbeltLoopbackOnly(t *testing.T) {
	requireSeatbelt(t)
	tr := newSandboxTree(t)
	p := tr.policy()
	helper := testBinary(t) + " ossandbox-darwin-helper"
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serve(t, l)
	_, port, _ := net.SplitHostPort(l.Addr().String())
	self := testBinary(t)
	allowed(t, p, tr.ws, self+" ossandbox-helper dial-tcp 127.0.0.1:"+port)
	allowed(t, p, tr.ws, self+" ossandbox-helper dial-tcp localhost:"+port)
	refused(t, p, tr.ws, self+" ossandbox-helper dial-tcp 1.1.1.1:443")
	refused(t, p, tr.ws, helper+" send-udp 1.1.1.1:53")
	if ok, out := run(t, p, tr.ws, helper+" resolve example.com"); ok {
		t.Errorf("resolved an outside name: %s", out)
	}
}

const xpcProbe = `#include <stdio.h>
#include <xpc/xpc.h>
int main(int argc, char **argv) {
	xpc_connection_t c = xpc_connection_create(argv[1], NULL);
	xpc_connection_set_event_handler(c, ^(xpc_object_t e) { (void)e; });
	xpc_connection_resume(c);
	xpc_object_t r = xpc_connection_send_message_with_reply_sync(c, xpc_dictionary_create(NULL, NULL, 0));
	if (r == XPC_ERROR_CONNECTION_INVALID) { printf("%s: connection invalid\n", argv[1]); return 1; }
	printf("%s: reached\n", argv[1]);
	return 0;
}
`

// An XPC service runs outside the caller's sandbox, so none is reachable, whatever the network.
func TestSeatbeltXPCServices(t *testing.T) {
	requireSeatbelt(t)
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip(err)
	}
	tr := newSandboxTree(t)
	src, probe := filepath.Join(tr.root, "xpcprobe.c"), filepath.Join(tr.root, "xpcprobe")
	if err := os.WriteFile(src, []byte(xpcProbe), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), cc, "-o", probe, src, "-framework", "Security", "-framework", "Automator").CombinedOutput(); err != nil {
		t.Skipf("can't build the XPC probe: %v: %s", err, out)
	}
	if out, err := exec.CommandContext(t.Context(), probe, "com.apple.CodeSigningHelper").CombinedOutput(); err != nil {
		t.Skipf("the probe reaches no XPC service even unsandboxed: %s", out)
	}
	for _, network := range []bool{false, true} {
		p := tr.policy()
		p.Network = network
		for _, service := range []string{"com.apple.authd", "com.apple.CodeSigningHelper", "com.apple.security.XPCTimeStampingService", "com.apple.automator.xpc.runner"} {
			if ok, out := run(t, p, tr.ws, probe+" "+service); ok || !strings.Contains(out, "connection invalid") {
				t.Errorf("network=%v: %s: ran=%v: %s", network, service, ok, out)
			}
		}
	}
}

func blocks(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Blocks
}

// fcntl 110 (F_TRANSFEREXTENTS) moves a file's preallocated space without a write the file rules see; 80 reaches the kernel on a read-only descriptor.
func TestSeatbeltFcntl(t *testing.T) {
	requireSeatbelt(t)
	tr := newSandboxTree(t)
	p := tr.policy()
	helper := testBinary(t) + " ossandbox-darwin-helper"
	outside := filepath.Join(tr.outside, "preallocated")
	f, err := os.Create(outside)
	if err != nil {
		t.Fatal(err)
	}
	if err := preallocate(f, 1<<20); err != nil {
		t.Skipf("F_PREALLOCATE: %v", err)
	}
	f.Close()
	before := blocks(t, outside)
	if err := os.WriteFile(filepath.Join(tr.ws, "dst"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	refused(t, p, tr.ws, helper+" fcntl 80 "+outside)
	refused(t, p, tr.ws, helper+" fcntl 110 "+outside+" dst")
	if after := blocks(t, outside); after != before {
		t.Errorf("the outside file went from %d blocks to %d", before, after)
	}
	allowed(t, p, tr.ws, helper+" fcntls f")
}

func requireSeatbelt(t *testing.T) {
	t.Helper()
	if m := requireSandbox(t); m != MethodSeatbelt {
		t.Skipf("%s isn't Seatbelt", m)
	}
}
