package sandboxbroker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/ossandbox"
)

func TestSandboxBrokerDirectories(t *testing.T) {
	p := ossandbox.Policy{StateDir: "/state", Writable: []string{"/private/tmp"}}
	dir, err := makeBrokerDir(t.Context(), &p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	refused := func(base string, policy ossandbox.Policy) {
		t.Helper()
		if d, err := privateBrokerDir(base, &policy); err == nil {
			_ = os.Remove(d)
			t.Fatalf("accepted %s with policy %+v", base, policy)
		}
	}
	refused("/private/tmp", p)
	refused(dir, ossandbox.Policy{StateDir: filepath.Dir(dir)})
	for _, root := range []string{"/", dir, filepath.Dir(dir), "/System/Volumes/Data", strings.ToUpper(dir)} {
		refused(dir, ossandbox.Policy{StateDir: "/state", Writable: []string{root}})
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	refused(link, p)
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	refused(dir, p)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone deny delete", dir).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	defer func() { _ = exec.CommandContext(t.Context(), "/bin/chmod", "-N", dir).Run() }()
	refused(dir, p)
}
