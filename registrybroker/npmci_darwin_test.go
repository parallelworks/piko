package registrybroker

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/ossandbox"
	"github.com/parallelworks/core/cmd/cli/cmd/code/registrybroker/npmci"
)

const (
	npmFixtureManifest = `{"name":"fixture","version":"1.0.0","dependencies":{"is-number":"7.0.0"},"scripts":{"postinstall":"node -e \"require('fs').writeFileSync('script-ran','yes')\""}}`
	npmFixtureLock     = `{"name":"fixture","version":"1.0.0","lockfileVersion":3,"packages":{"":{"name":"fixture","version":"1.0.0","dependencies":{"is-number":"7.0.0"}},"node_modules/is-number":{"version":"7.0.0","resolved":"https://registry.npmjs.org/is-number/-/is-number-7.0.0.tgz","integrity":"sha512-41Cifkg6e8TylSpdtTpeLVMqvSBEVzTttHvERD741+pnZ8ANv0004MRL43QKPDlK9cGvNp6NZWZUBlbGXYxxng=="}}}`
	// The SHA-256 of is-number 7.0.0's index.js.
	npmFixtureIndex = "04255e482e181687823a95b207802ddd32e746c65dce4c95a5176fc192735960"
)

func requireNpmAdapter(t *testing.T) {
	t.Helper()
	if _, err := ossandbox.Available(t.Context()); err != nil {
		t.Skip(err)
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm isn't installed")
	}
	if exec.CommandContext(t.Context(), "node", "--input-type=module-typescript", "--eval", "const ok: boolean = true").Run() != nil {
		t.Skip("this node can't run TypeScript")
	}
}

func shellQuote(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

// The real handler maps the lock's pin to the registry's tarball, and stock npm installs only what matched its digest.
func TestSeatbeltOfflineNpmCi(t *testing.T) {
	requireNpmAdapter(t)
	fixture, err := os.ReadFile("npmci/testdata/is-number-7.0.0.tgz")
	if err != nil {
		t.Fatal(err)
	}
	for _, badHash := range []bool{false, true} {
		t.Run(fmt.Sprintf("badHash=%t", badHash), func(t *testing.T) {
			// Short enough for a Unix socket path.
			base, err := os.MkdirTemp("/private/tmp", "pw-npm-fixture-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(base) })
			workspace := filepath.Join(base, "project")
			if err := os.Mkdir(workspace, 0o700); err != nil {
				t.Fatal(err)
			}
			for name, data := range map[string]string{"package.json": npmFixtureManifest, "package-lock.json": npmFixtureLock} {
				if err := os.WriteFile(filepath.Join(workspace, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			socket := filepath.Join(base, "registry.sock")
			l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			reads := make(chan string, 2)
			h := mockHandler(func(r *http.Request) (*http.Response, error) {
				reads <- r.Method + " " + r.URL.String()
				if badHash {
					return response("different fixture"), nil
				}
				return response(string(fixture)), nil
			})
			srv := &http.Server{Handler: h, ReadHeaderTimeout: time.Second}
			go func() { _ = srv.Serve(l) }()
			t.Cleanup(func() { _ = srv.Close() })
			policy := ossandbox.Policy{Writable: []string{workspace}, Sockets: []string{socket}}
			wrapped, err := ossandbox.Wrap(t.Context(), policy, "/bin/sh", "exec "+shellQuote(npmci.Args()), workspace)
			if err != nil {
				t.Fatal(err)
			}
			defer wrapped.Close()
			cmd := exec.CommandContext(t.Context(), wrapped.Argv[0], wrapped.Argv[1:]...)
			cmd.Dir = workspace
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + workspace, "TMPDIR=" + workspace, "PW_SANDBOX_BROKER_SOCKET=" + socket}
			for k, v := range policy.Environ(wrapped.Method) {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			if err := wrapped.Prepare(cmd); err != nil {
				t.Fatal(err)
			}
			out, err := cmd.CombinedOutput()
			if badHash {
				if err == nil || !strings.Contains(string(out), "SHA-512 doesn't match") {
					t.Fatalf("corrupt archive: %v: %s", err, out)
				}
				if _, err := os.Stat(filepath.Join(workspace, "node_modules")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("npm ran after a mismatch: %v", err)
				}
			} else {
				if err != nil {
					t.Fatalf("npm ci: %v: %s", err, out)
				}
				installed, err := os.ReadFile(filepath.Join(workspace, "node_modules", "is-number", "index.js"))
				if err != nil {
					t.Fatal(err)
				}
				if got := fmt.Sprintf("%x", sha256.Sum256(installed)); got != npmFixtureIndex {
					t.Errorf("installed index.js SHA-256 = %s", got)
				}
				if got, err := os.ReadFile(filepath.Join(workspace, "package-lock.json")); err != nil || !bytes.Equal(got, []byte(npmFixtureLock)) {
					t.Fatalf("the lockfile changed: %v", err)
				}
				if _, err := os.Stat(filepath.Join(workspace, "script-ran")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("a lifecycle script ran: %v", err)
				}
			}
			if len(reads) != 1 {
				t.Fatalf("upstream reads: %d", len(reads))
			}
			if got := <-reads; got != "GET https://registry.npmjs.org/is-number/-/is-number-7.0.0.tgz" {
				t.Errorf("upstream read %q", got)
			}
		})
	}
}
