package piko

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/registrybroker"
	"github.com/parallelworks/piko/internal/sandboxbroker"
	"github.com/parallelworks/piko/ossandbox"
)

type fixtureBroker struct {
	http.HandlerFunc
	closed bool
}

func (b *fixtureBroker) CloseIdleConnections() { b.closed = true }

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
			cmd := newSandboxCmdWithBroker(func(p registrybroker.Policy) sandboxbroker.Handler {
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
