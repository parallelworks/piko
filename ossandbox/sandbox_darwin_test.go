package ossandbox

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/creack/pty"
)

// The test holds a pty as another Terminal window or SSH session would; reading its device takes what's typed there.
func TestSandboxKeepsOtherTerminals(t *testing.T) {
	requireSandbox(t)
	tr := newSandboxTree(t)
	master, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		master.Close()
		tty.Close()
	})
	const typed = "typed-in-another-window"
	cmd := command(t, tr.policy(), tr.ws, `IFS= read -r line < `+tty.Name()+` && echo "read: $line"`)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := master.WriteString(typed + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil || strings.Contains(out.String(), typed) || !strings.Contains(out.String(), "Operation not permitted") {
		t.Fatalf("a sandboxed command read another terminal: %v: %s", err, out.String())
	}
	if ok, out := run(t, tr.policy(), tr.ws, "echo x > "+tty.Name()); ok || !strings.Contains(out, "Operation not permitted") {
		t.Fatalf("a sandboxed command wrote another terminal: %s", out)
	}
}

func TestSandboxOwnTerminals(t *testing.T) {
	requireSandbox(t)
	tr := newSandboxTree(t)
	t.Run("a pty it allocates", func(t *testing.T) {
		if ok, out := run(t, tr.policy(), tr.ws, "script -q /dev/null echo own-pty"); !ok || !strings.Contains(out, "own-pty") {
			t.Fatalf("script couldn't use the pty it allocated: %s", out)
		}
	})
	t.Run("the terminal it was started on", func(t *testing.T) {
		inner := command(t, tr.policy(), tr.ws, "stty size </dev/tty && echo tty >/dev/tty && stty -g >/dev/null && echo inherited")
		cmd := exec.CommandContext(t.Context(), "/usr/bin/script", append([]string{"-q", "/dev/null"}, inner.Args...)...)
		cmd.Dir, cmd.Env = inner.Dir, inner.Env
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "inherited") {
			t.Fatalf("the command couldn't use its own terminal: %v: %s", err, out)
		}
	})
}

// ramDisk attaches a small RAM disk, whose devices the user owns and can read as a user in the operator group can read every disk.
func ramDisk(t *testing.T) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "hdiutil", "attach", "-nomount", "ram://2048").Output()
	fields := strings.Fields(string(out))
	if err != nil || len(fields) == 0 {
		t.Fatalf("hdiutil attach: %v: %s", err, out)
	}
	dev := fields[0]
	t.Cleanup(func() {
		_ = exec.CommandContext(context.WithoutCancel(t.Context()), "hdiutil", "detach", "-force", dev).Run()
	})
	if f, err := os.Open(dev); err != nil {
		t.Fatalf("the RAM disk isn't readable outside the sandbox: %v", err)
	} else {
		f.Close()
	}
	return dev
}

func TestSandboxKeepsDevicesClosed(t *testing.T) {
	requireSandbox(t)
	tr := newSandboxTree(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	disk := ramDisk(t)
	devices := []string{"/dev/console", disk, strings.Replace(disk, "/dev/disk", "/dev/rdisk", 1)}
	for _, pattern := range []string{"/dev/bpf0", "/dev/cu.*"} {
		if matches, _ := filepath.Glob(pattern); len(matches) > 0 {
			devices = append(devices, matches[0])
		}
	}
	for _, dev := range devices {
		// Not permitted, rather than the user's permissions refusing it.
		if ok, out := run(t, tr.policy(), tr.ws, self+" ossandbox-helper open "+dev); ok || !strings.Contains(out, "operation not permitted") {
			t.Errorf("opening %s for reading: ran=%v: %s", dev, ok, out)
		}
	}
}

func TestSandboxHidesOtherProcesses(t *testing.T) {
	requireSandbox(t)
	tr := newSandboxTree(t)
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		t.Skip("lsof isn't installed")
	}
	if _, out := run(t, tr.policy(), tr.ws, fmt.Sprintf("%s -w -p %d", lsof, os.Getpid())); strings.TrimSpace(out) != "" {
		t.Errorf("lsof listed a process outside the sandbox:\n%s", out)
	}
	if ok, out := run(t, tr.policy(), tr.ws, lsof+" -w -a -d cwd -p $$"); !ok || !strings.Contains(out, tr.ws) {
		t.Errorf("lsof couldn't list the command's own working directory: %s", out)
	}
}
