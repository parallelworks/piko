package code

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/ossandbox"
	"github.com/parallelworks/core/cmd/cli/cmd/code/registrybroker"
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

func TestSandboxBrokerCommandCurl(t *testing.T) {
	if _, err := ossandbox.Available(t.Context()); err != nil {
		t.Skipf("no Seatbelt: %v", err)
	}
	setTestHome(t)
	t.Chdir(t.TempDir())
	writeUserCode(t, `{"sandbox":{"allowLocalhost":true}}`)
	for _, tc := range []struct {
		flag, route string
		policy      registrybroker.Policy
		cancel      bool
	}{
		{"--registry-access", "/npm/react", registrybroker.Policy{Registries: true}, false},
		{"--github-read", "/github/repos/octocat/example", registrybroker.Policy{GitHub: true}, true},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			started := make(chan string, 1)
			observed := make(chan struct{})
			fixture := &fixtureBroker{HandlerFunc: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.RequestURI != tc.route {
					t.Errorf("got %s %s", r.Method, r.RequestURI)
				}
				started <- r.Context().Value(http.LocalAddrContextKey).(net.Addr).String()
				if tc.cancel {
					<-r.Context().Done()
					return
				}
				select {
				case <-observed:
					_, _ = io.WriteString(w, "fixture metadata")
				case <-r.Context().Done():
				}
			}}
			cmd := newSandboxCmdWithBroker(func(p registrybroker.Policy) sandboxBrokerHandler {
				if p != tc.policy {
					t.Errorf("broker received policy %+v", p)
				}
				return fixture
			})
			cmd.SetArgs([]string{tc.flag, "--", "/bin/sh", "-c", `test "$PW_SANDBOX" = seatbelt && test "$PW_SANDBOX_NETWORK_DISABLED" = 1 && exec /usr/bin/curl -qfsS --noproxy '*' --unix-socket "$PW_SANDBOX_BROKER_SOCKET" http://broker` + tc.route})
			var out, diag bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&diag)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- cmd.ExecuteContext(ctx) }()
			var socket string
			select {
			case socket = <-started:
			case err := <-done:
				t.Fatalf("before GET: %v; %s%s", err, out.String(), diag.String())
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if tc.cancel {
				for path, want := range map[string]os.FileMode{socket: 0o600, filepath.Dir(socket): 0o700} {
					if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
						t.Errorf("%s: %v, %v; want %o", path, info, err, want)
					}
				}
				cancel()
			}
			close(observed)
			select {
			case err := <-done:
				if !tc.cancel && (err != nil || out.String() != "fixture metadata") {
					t.Errorf("GET: %v, output %q, stderr %q", err, out.String(), diag.String())
				}
				// The command reports the socket it was granted.
				if !strings.Contains(diag.String(), "OS sandbox selected: seatbelt") || !strings.Contains(diag.String(), "selected Unix sockets allowed") {
					t.Errorf("stderr = %q, want the selected sandbox and its socket grant", diag.String())
				}
			case <-time.After(10 * time.Second):
				t.Fatal("command didn't return")
			}
			if !fixture.closed {
				t.Error("upstream connections not closed")
			}
			if _, err := os.Stat(filepath.Dir(socket)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("private socket directory after command: %v", err)
			}
		})
	}
}
