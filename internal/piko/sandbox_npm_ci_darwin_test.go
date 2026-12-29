package piko

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/registrybroker"
	"github.com/parallelworks/piko/internal/sandboxbroker"
	"github.com/parallelworks/piko/ossandbox"
	"github.com/spf13/cobra"
)

// pw piko sandbox-npm-ci runs stock npm under Seatbelt, reaching only its own broker socket.
func TestSandboxNpmCi(t *testing.T) {
	if _, err := ossandbox.Available(t.Context()); err != nil {
		t.Skip(err)
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm isn't installed")
	}
	if exec.CommandContext(t.Context(), "node", "--input-type=module-typescript", "--eval", "const ok: boolean = true").Run() != nil {
		t.Skip("this node can't run TypeScript")
	}
	fixture, err := os.ReadFile(filepath.Join("..", "registrybroker", "npmci", "testdata", "is-number-7.0.0.tgz"))
	if err != nil {
		t.Fatal(err)
	}
	const (
		manifest = `{"name":"fixture","version":"1.0.0","dependencies":{"is-number":"7.0.0"},"scripts":{"postinstall":"node -e \"require('fs').writeFileSync('script-ran','yes')\""}}`
		lock     = `{"name":"fixture","version":"1.0.0","lockfileVersion":3,"packages":{"":{"name":"fixture","version":"1.0.0","dependencies":{"is-number":"7.0.0"}},"node_modules/is-number":{"version":"7.0.0","resolved":"https://registry.npmjs.org/is-number/-/is-number-7.0.0.tgz","integrity":"sha512-41Cifkg6e8TylSpdtTpeLVMqvSBEVzTttHvERD741+pnZ8ANv0004MRL43QKPDlK9cGvNp6NZWZUBlbGXYxxng=="}}}`
	)
	setTestHome(t)
	t.Run("refused without the flag", func(t *testing.T) {
		cmd := newSandboxNpmCiCmd(func() *cobra.Command { t.Fatal("ran the sandbox without --registry-access"); return nil })
		cmd.SetArgs([]string{}) // nil would take the test binary's own
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "--registry-access") {
			t.Fatalf("err = %v", err)
		}
	})
	for _, badHash := range []bool{false, true} {
		t.Run(fmt.Sprintf("badHash=%t", badHash), func(t *testing.T) {
			t.Chdir(t.TempDir())
			for name, data := range map[string]string{"package.json": manifest, "package-lock.json": lock} {
				if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var reads int
			cmd := newSandboxNpmCiCmd(func() *cobra.Command {
				return newSandboxCmdWithBroker(func(p registrybroker.Policy) sandboxbroker.Handler {
					if !p.Registries || p.GitHub {
						t.Errorf("broker policy %+v, want registries only", p)
					}
					return &fixtureBroker{HandlerFunc: func(w http.ResponseWriter, r *http.Request) {
						reads++
						if r.Method != http.MethodGet || r.RequestURI != "/npm/is-number/-/is-number-7.0.0.tgz" {
							t.Errorf("broker request %s %s", r.Method, r.RequestURI)
						}
						w.Header().Set("Content-Type", "application/gzip")
						if badHash {
							_, _ = w.Write([]byte("different fixture"))
							return
						}
						_, _ = w.Write(fixture)
					}}
				})
			})
			cmd.SetArgs([]string{"--registry-access"})
			// As pw's root command does, so what prints is the inner sandbox command's.
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			err := cmd.ExecuteContext(t.Context())
			if badHash {
				if err == nil || !strings.Contains(out.String(), "SHA-512 doesn't match") {
					t.Fatalf("corrupt archive: %v: %s", err, &out)
				}
				if strings.Contains(out.String(), "Usage:") || strings.Contains(out.String(), "Error:") {
					t.Errorf("the inner sandbox command reported its own error: %s", &out)
				}
				if _, err := os.Stat("node_modules"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("npm ran after a mismatch: %v", err)
				}
			} else {
				if err != nil {
					t.Fatalf("npm ci: %v: %s", err, &out)
				}
				installed, err := os.ReadFile(filepath.Join("node_modules", "is-number", "index.js"))
				if err != nil {
					t.Fatal(err)
				}
				if got := fmt.Sprintf("%x", sha256.Sum256(installed)); got != "04255e482e181687823a95b207802ddd32e746c65dce4c95a5176fc192735960" {
					t.Errorf("installed index.js SHA-256 = %s", got)
				}
				if got, err := os.ReadFile("package-lock.json"); err != nil || !bytes.Equal(got, []byte(lock)) {
					t.Fatalf("the lockfile changed: %v", err)
				}
				if _, err := os.Stat("script-ran"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("a lifecycle script ran: %v", err)
				}
			}
			if reads != 1 {
				t.Fatalf("broker reads: %d", reads)
			}
		})
	}
}
