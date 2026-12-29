package piko

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
)

func executeBash(t *testing.T, tool *BashTool, args bashArgs) string {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Execute(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func TestBashWorkdirIsPerCommand(t *testing.T) {
	workspace := t.TempDir()
	for _, name := range []string{"sub/nested", "with spaces ' $d `x`"} {
		if err := os.MkdirAll(filepath.Join(workspace, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tool := &BashTool{workspace: workspace, engine: permissions.NewEngine(permissions.ModeBypass, nil)}
	for _, workdir := range []string{"", ".", "sub", filepath.Join(workspace, "sub"), "sub/..", "with spaces ' $d `x`"} {
		t.Run(workdir, func(t *testing.T) {
			want := workdir
			if !filepath.IsAbs(want) {
				want = filepath.Join(workspace, want)
			}
			if got := executeBash(t, tool, bashArgs{Command: "pwd -P", Workdir: workdir}); got != fspath.Canonicalize(want) {
				t.Fatalf("pwd = %q, want %q", got, fspath.Canonicalize(want))
			}
			if got := executeBash(t, tool, bashArgs{Command: "pwd -P"}); got != fspath.Canonicalize(workspace) {
				t.Fatalf("next call inherited workdir: %q", got)
			}
		})
	}
	executeBash(t, tool, bashArgs{Command: "cd nested; export PW_CODE_WORKDIR_TEST=set", Workdir: "sub"})
	if got := executeBash(t, tool, bashArgs{Command: "pwd -P; printf '%s' \"${PW_CODE_WORKDIR_TEST:-unset}\""}); got != fspath.Canonicalize(workspace)+"\nunset" {
		t.Fatalf("shell state carried over: %q", got)
	}
}

func TestBashWorkdirInvalidDoesNotRun(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tool := &BashTool{workspace: workspace, engine: permissions.NewEngine(permissions.ModeBypass, nil)}
	for _, workdir := range []string{"missing", "file", "~/missing", "\x00"} {
		t.Run(workdir, func(t *testing.T) {
			out := executeBash(t, tool, bashArgs{Command: "touch should-not-run", Workdir: workdir})
			if !strings.HasPrefix(out, "Error:") || !strings.Contains(out, "workdir") {
				t.Fatalf("invalid workdir result = %q", out)
			}
			if _, err := os.Stat(filepath.Join(workspace, "should-not-run")); !os.IsNotExist(err) {
				t.Fatalf("command ran despite invalid workdir: %v", err)
			}
		})
	}
}

func TestBashWorkdirOutsideRequiresConfirmation(t *testing.T) {
	workspace, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workspace, "link")); err != nil {
		t.Fatal(err)
	}
	for _, workdir := range []string{outside, "link"} {
		for _, mode := range []permissions.Mode{permissions.ModeAcceptEdits, permissions.ModeReadOnly, permissions.ModePlan} {
			t.Run(workdir+"/"+mode.String(), func(t *testing.T) {
				tool := &BashTool{
					workspace: workspace,
					engine:    permissions.NewEngine(mode, permissions.NewAllowlist([]string{"Bash(pwd:*)"})),
				}
				args := bashArgs{Command: "pwd -P", Workdir: workdir}
				if out := executeBash(t, tool, args); !strings.Contains(out, "cannot prompt") {
					t.Fatalf("outside workdir ran without confirmation: %q", out)
				}
				allow, prompts := false, 0
				tool.ConfirmDangerous = func(_ context.Context, _, command, reason string) approval.Answer {
					prompts++
					if command != args.Command || !strings.Contains(reason, fspath.Canonicalize(outside)) {
						t.Errorf("confirmation omitted execution context: %q, %q", command, reason)
					}
					return approval.Answer{Allowed: allow, DenyMessage: "stay in the workspace"}
				}
				raw, _ := json.Marshal(args)
				_, err := tool.Execute(t.Context(), raw)
				declined(t, err)
				allow = true
				if out := executeBash(t, tool, args); out != fspath.Canonicalize(outside) {
					t.Fatalf("approved command ran in %q", out)
				}
				if prompts != 2 {
					t.Fatalf("prompts = %d, want 2", prompts)
				}
			})
		}
	}
	tool := &BashTool{workspace: workspace, engine: permissions.NewEngine(permissions.ModeBypass, nil)}
	if out := executeBash(t, tool, bashArgs{Command: "pwd -P", Workdir: outside}); out != fspath.Canonicalize(outside) {
		t.Fatalf("bypass command = %q", out)
	}
}

func TestBashWorkdirKeepsWorkspaceBoundary(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(filepath.Join(workspace, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	engine := permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"Bash(touch:*)"}))
	tool := &BashTool{workspace: workspace, engine: engine}
	if out := executeBash(t, tool, bashArgs{Command: "touch ../inside", Workdir: "sub"}); out != "(no output)" {
		t.Fatalf("workspace-relative write rejected: %q", out)
	}
	if _, err := os.Stat(filepath.Join(workspace, "inside")); err != nil {
		t.Fatal(err)
	}
	if out := executeBash(t, tool, bashArgs{Command: "touch ../../outside", Workdir: "sub"}); !strings.Contains(out, "cannot prompt") {
		t.Fatalf("workspace boundary changed with workdir: %q", out)
	}
	if _, err := os.Stat(filepath.Join(workspace, "..", "outside")); !os.IsNotExist(err) {
		t.Fatalf("unapproved write ran: %v", err)
	}
	for _, mode := range []permissions.Mode{permissions.ModeReadOnly, permissions.ModePlan} {
		tool.engine.SetMode(mode)
		out := executeBash(t, tool, bashArgs{Command: "touch forbidden", Workdir: "sub", DangerouslyDisableSandbox: new(true)})
		if !strings.Contains(out, "blocked") {
			t.Fatalf("%s mutation was not blocked: %q", mode, out)
		}
	}
}

func TestBashWorkdirBackground(t *testing.T) {
	workspace := t.TempDir()
	if err := os.Mkdir(filepath.Join(workspace, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	exited := make(chan *shellTask, 1)
	reg := newShellTaskRegistry(nil, func(task *shellTask) { exited <- task }, nil)
	t.Cleanup(func() { reg.KillAllAndWait(t.Context()) })
	tool := &BashTool{workspace: workspace, engine: permissions.NewEngine(permissions.ModeBypass, nil), shells: reg}
	for _, workdir := range []string{"sub", ""} {
		out := executeBash(t, tool, bashArgs{Command: "pwd -P", Workdir: workdir, RunInBackground: new(true)})
		if !strings.Contains(out, "Command running in background") {
			t.Fatalf("background command failed: %q", out)
		}
		task := waitShellExit(t, exited)
		output, _ := task.consume()
		if got, want := strings.TrimSpace(output), fspath.Canonicalize(filepath.Join(workspace, workdir)); got != want {
			t.Fatalf("background pwd = %q, want %q", got, want)
		}
	}
}
