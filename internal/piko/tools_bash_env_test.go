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

func TestBashEnvOverridesArePerCommand(t *testing.T) {
	t.Setenv("PW_CODE_ENV_TEST", "parent")
	t.Setenv("PW_CODE_ENV_EMPTY", "parent")
	t.Setenv("PW_CODE_ENV_INHERITED", "inherited")
	for _, background := range []bool{false, true} {
		name := "foreground"
		if background {
			name = "background"
		}
		t.Run(name, func(t *testing.T) {
			workspace := t.TempDir()
			if err := os.Mkdir(filepath.Join(workspace, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			exited := make(chan *shellTask, 1)
			reg := newShellTaskRegistry(nil, func(task *shellTask) { exited <- task }, nil)
			t.Cleanup(func() { reg.KillAllAndWait(t.Context()) })
			tool := &BashTool{workspace: workspace, engine: permissions.NewEngine(permissions.ModeBypass, nil), shells: reg}
			run := func(args bashArgs) string {
				args.RunInBackground = new(background)
				out := executeBash(t, tool, args)
				if !background {
					return out
				}
				if !strings.Contains(out, "Command running in background") {
					t.Fatalf("background launch failed: %q", out)
				}
				task := waitShellExit(t, exited)
				if _, exitCode := task.snapshot(); exitCode != 0 {
					t.Fatalf("background exit code = %d", exitCode)
				}
				out, _ = task.consume()
				return strings.TrimSpace(out)
			}
			literal := "literal ' \" $PWD $(touch injected) `touch injected` * =\nsecond line"
			args := bashArgs{
				Command: `pwd -P; bash -c 'printf "%s\n<%s>:%s\n%s" "$PW_CODE_ENV_TEST" "$PW_CODE_ENV_EMPTY" "${PW_CODE_ENV_EMPTY+set}" "$PW_CODE_ENV_INHERITED"'`,
				Workdir: "sub",
				Env: map[string]string{
					"PW_CODE_ENV_TEST":  literal,
					"PW_CODE_ENV_EMPTY": "",
				},
			}
			want := fspath.Canonicalize(filepath.Join(workspace, "sub")) + "\n" + literal + "\n<>:set\ninherited"
			if got := run(args); got != want {
				t.Fatalf("command environment = %q, want %q", got, want)
			}
			if _, err := os.Stat(filepath.Join(workspace, "sub", "injected")); !os.IsNotExist(err) {
				t.Fatalf("environment value was executed: %v", err)
			}
			if got := os.Getenv("PW_CODE_ENV_TEST"); got != "parent" {
				t.Fatalf("parent environment changed to %q", got)
			}
			args.Env = nil
			args.Workdir = ""
			want = fspath.Canonicalize(workspace) + "\nparent\n<parent>:set\ninherited"
			if got := run(args); got != want {
				t.Fatalf("next call inherited overrides: %q", got)
			}
		})
	}
}

func TestBashEnvRejectsInvalidInput(t *testing.T) {
	tool := &BashTool{workspace: t.TempDir(), engine: permissions.NewEngine(permissions.ModeBypass, nil)}
	for _, env := range []map[string]string{
		{"": "x"}, {"A=B": "x"}, {"1BAD": "x"}, {"BAD-NAME": "x"}, {"BAD\x00NAME": "x"}, {"VALID": "sensitive\x00value"},
	} {
		for _, background := range []bool{false, true} {
			raw, err := json.Marshal(bashArgs{Command: "touch should-not-run", Env: env, RunInBackground: new(background)})
			if err != nil {
				t.Fatal(err)
			}
			_, err = tool.Execute(t.Context(), raw)
			if err == nil || !strings.HasPrefix(err.Error(), "invalid env") {
				t.Fatalf("invalid env result = %v", err)
			}
			if strings.Contains(err.Error(), "sensitive") {
				t.Fatalf("validation exposed the env value: %v", err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(tool.workspace, "should-not-run")); !os.IsNotExist(err) {
		t.Fatalf("invalid env command executed: %v", err)
	}
	if _, err := tool.Execute(t.Context(), json.RawMessage(`{"command":"true","env":{"CI":1}}`)); err == nil {
		t.Fatal("non-string env value was accepted")
	}
}

func TestBashEnvOverridesRequireConfirmation(t *testing.T) {
	for _, mode := range []permissions.Mode{permissions.ModeAcceptEdits, permissions.ModeReadOnly, permissions.ModePlan} {
		t.Run(mode.String(), func(t *testing.T) {
			workspace := t.TempDir()
			startup := filepath.Join(workspace, "startup.sh")
			if err := os.WriteFile(startup, []byte("touch startup-ran\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			tool := &BashTool{
				workspace: workspace,
				engine:    permissions.NewEngine(mode, permissions.NewAllowlist([]string{"Bash(pwd:*)"})),
			}
			args := bashArgs{Command: "pwd -P", Env: map[string]string{"BASH_ENV": startup}}
			if out := executeBash(t, tool, args); !strings.Contains(out, "cannot prompt") {
				t.Fatalf("env overrides ran without approval: %q", out)
			}
			if _, err := os.Stat(filepath.Join(workspace, "startup-ran")); !os.IsNotExist(err) {
				t.Fatalf("startup file ran before approval: %v", err)
			}
			allow, prompts := false, 0
			tool.ConfirmDangerous = func(_ context.Context, _, command, reason string) approval.Answer {
				prompts++
				if command != "pwd -P" || !strings.Contains(reason, "BASH_ENV") || strings.Contains(reason, startup) {
					t.Errorf("unexpected confirmation: %q, %q", command, reason)
				}
				return approval.Answer{Allowed: allow, DenyMessage: "do not run"}
			}
			raw, _ := json.Marshal(args)
			_, err := tool.Execute(t.Context(), raw)
			declined(t, err)
			allow = true
			if out := executeBash(t, tool, args); out != fspath.Canonicalize(workspace) {
				t.Fatalf("approved env command result = %q", out)
			}
			if _, err := os.Stat(filepath.Join(workspace, "startup-ran")); err != nil {
				t.Fatal(err)
			}
			if prompts != 2 {
				t.Fatalf("prompts = %d, want 2", prompts)
			}
			if mode != permissions.ModeAcceptEdits {
				args.Command = "touch forbidden"
				if out := executeBash(t, tool, args); !strings.Contains(out, "blocked") || prompts != 2 {
					t.Fatalf("env overrides bypassed mutation restriction: %q", out)
				}
			}
		})
	}
}
