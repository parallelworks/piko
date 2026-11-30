package code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/ossandbox"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/core/internal/paths"
	"github.com/parallelworks/core/internal/testwait"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// writeUserCode writes the user's own code.json.
func writeUserCode(t *testing.T, content string) {
	t.Helper()
	path, err := settings.FilePath()
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, content)
}

// The sandbox is a trust boundary: a workspace file may turn it on or close loopback, never the reverse.
func TestSandboxSettingIsOneWay(t *testing.T) {
	for name, c := range map[string]struct {
		user, workspace    string
		enabled, localhost bool
	}{
		"off by default":                             {enabled: false, localhost: false},
		"the user's":                                 {user: `{"enabled":true}`, enabled: true, localhost: false},
		"the user's loopback":                        {user: `{"enabled":true,"allowLocalhost":true}`, enabled: true, localhost: true},
		"a workspace turns it on":                    {workspace: `{"enabled":true}`, enabled: true, localhost: false},
		"a workspace can't turn it off":              {user: `{"enabled":true}`, workspace: `{"enabled":false}`, enabled: true, localhost: false},
		"a workspace closes loopback":                {user: `{"enabled":true,"allowLocalhost":true}`, workspace: `{"allowLocalhost":false}`, enabled: true, localhost: false},
		"a workspace can't open loopback":            {user: `{"enabled":true}`, workspace: `{"allowLocalhost":true}`, enabled: true, localhost: false},
		"nor open it where the user set nothing":     {workspace: `{"enabled":true,"allowLocalhost":true}`, enabled: true, localhost: false},
		"the user's off stays off with no workspace": {user: `{"enabled":false}`, enabled: false, localhost: false},
	} {
		t.Run(name, func(t *testing.T) {
			setTestHome(t)
			ws := t.TempDir()
			if c.user != "" {
				writeUserCode(t, `{"sandbox":`+c.user+`}`)
			}
			if c.workspace != "" {
				writeTestFile(t, filepath.Join(ws, ".agents", "settings.json"), `{"sandbox":`+c.workspace+`}`)
				noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
			}
			s := LoadSettings(ws)
			if s.SandboxEnabled() != c.enabled || s.SandboxLocalhost() != c.localhost {
				t.Errorf("enabled=%v localhost=%v, want %v %v", s.SandboxEnabled(), s.SandboxLocalhost(), c.enabled, c.localhost)
			}
		})
	}
	t.Run("an untrusted workspace", func(t *testing.T) {
		setTestHome(t)
		ws := t.TempDir()
		writeTestFile(t, filepath.Join(ws, ".agents", "settings.json"), `{"sandbox":{"enabled":true}}`)
		if LoadSettings(ws).SandboxEnabled() {
			t.Error("a workspace file the user hasn't trusted turned the sandbox on")
		}
	})
}

// sandboxedAgent is an agent in bypass mode, so nothing asks, in a repository, with the sandbox setting on.
func sandboxedAgent(t *testing.T) (a *Agent, ws, home string) {
	t.Helper()
	home = canonicalizePath(setTestHome(t))
	if _, err := ossandbox.Available(t.Context()); err != nil {
		t.Skipf("no OS sandbox here: %v", err)
	}
	writeUserCode(t, `{"sandbox":{"enabled":true}}`)
	ws = canonicalizePath(t.TempDir())
	gitInit(t, ws)
	a = NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass})
	t.Cleanup(func() { a.Close(t.Context()) })
	return a, ws, home
}

func TestBashRunsSandboxed(t *testing.T) {
	a, ws, home := sandboxedAgent(t)
	settingsFile := filepath.Join(home, ".config", "pw", "code.json")
	before, _ := os.ReadFile(settingsFile)

	if got := callTool(t, a, "Bash", map[string]any{"command": `echo "[$PW_SANDBOX]"; echo x > notes.txt`}); strings.Contains(got, "[]") || !strings.Contains(got, "[") {
		t.Errorf("a command ran outside the sandbox: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "notes.txt")); string(got) != "x\n" {
		t.Errorf("the workspace wasn't writable: %q", got)
	}
	for _, command := range []string{"echo x >> " + settingsFile, "git -c user.name=t -c user.email=t@t commit -q --allow-empty -m sandboxed"} {
		if got := callTool(t, a, "Bash", map[string]any{"command": command}); !strings.Contains(got, "Exit code") {
			t.Errorf("%s ran in the sandbox: %q", command, got)
		}
	}
	if after, _ := os.ReadFile(settingsFile); !bytes.Equal(after, before) {
		t.Errorf("the user's settings changed: %q", after)
	}

	// A command that asks to leave the sandbox runs outside it.
	if got := callTool(t, a, "Bash", map[string]any{"command": `echo "[$PW_SANDBOX]"; git -c user.name=t -c user.email=t@t commit -q --allow-empty -m outside`, "dangerouslyDisableSandbox": true}); !strings.Contains(got, "[]") {
		t.Errorf("dangerouslyDisableSandbox still ran it sandboxed: %q", got)
	}
	if got := runGit(t, ws, "log", "-1", "--format=%s"); got != "outside" {
		t.Errorf("last commit = %q", got)
	}

	// In the background and in a monitor too.
	callTool(t, a, "Bash", map[string]any{"command": `echo "[$PW_SANDBOX]" > bg.txt`, "run_in_background": true})
	callTool(t, a, "Monitor", map[string]any{"command": `echo "[$PW_SANDBOX]" > monitor.txt`, "description": "sandbox"})
	for _, name := range []string{"bg.txt", "monitor.txt"} {
		path := filepath.Join(ws, name)
		testwait.Within(t, 10*time.Second, name+" to be written", func() bool {
			got, _ := os.ReadFile(path)
			return len(got) > 0
		})
		if got, _ := os.ReadFile(path); strings.Contains(string(got), "[]") {
			t.Errorf("%s: ran outside the sandbox: %q", name, got)
		}
	}
	if !strings.Contains(a.currentTools().tool("Bash").Description(), "dangerouslyDisableSandbox") {
		t.Error("Bash's description doesn't say how to leave the sandbox")
	}
}

// A machine that can't sandbox runs the command as before and says so.
func TestBashOutsideAnUnavailableSandbox(t *testing.T) {
	setTestHome(t)
	writeUserCode(t, `{"sandbox":{"enabled":true}}`)
	available := shellSandboxAvailable
	shellSandboxAvailable = func(ctx context.Context) (ossandbox.Method, error) {
		return "", errors.New("no sandbox on this test machine")
	}
	t.Cleanup(func() { shellSandboxAvailable = available })
	ws := canonicalizePath(t.TempDir())
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass})
	t.Cleanup(func() { a.Close(t.Context()) })
	got := callTool(t, a, "Bash", map[string]any{"command": `echo "[$PW_SANDBOX]"`})
	if !strings.Contains(got, "[]") || !strings.Contains(got, "ran outside the sandbox: no sandbox on this test machine") {
		t.Errorf("got %q", got)
	}
	writeUserCode(t, `{}`)
	if got := callTool(t, a, "Bash", map[string]any{"command": "true"}); strings.Contains(got, "sandbox") {
		t.Errorf("with the setting off: %q", got)
	}
}

// A sandbox this machine has but can't build, as when a sandboxed command replaced its build cache with a file, refuses the command rather than run it outside.
func TestBashRefusedWhenTheSandboxCantBeBuilt(t *testing.T) {
	setTestHome(t)
	writeUserCode(t, `{"sandbox":{"enabled":true}}`)
	available := shellSandboxAvailable
	shellSandboxAvailable = func(ctx context.Context) (ossandbox.Method, error) { return ossandbox.MethodSeatbelt, nil }
	t.Cleanup(func() { shellSandboxAvailable = available })
	cache, err := paths.CachePath(sandboxCacheDir, "go-build")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, cache, "")
	ws := canonicalizePath(t.TempDir())
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass})
	t.Cleanup(func() { a.Close(t.Context()) })
	got := callTool(t, a, "Bash", map[string]any{"command": "touch made"})
	if !strings.Contains(got, "couldn't sandbox the command") {
		t.Errorf("got %q", got)
	}
	if _, err := os.Stat(filepath.Join(ws, "made")); !os.IsNotExist(err) {
		t.Errorf("the command ran outside the sandbox: %v", err)
	}
}

func TestSkillShellInjectionRunsSandboxed(t *testing.T) {
	_, ws, _ := sandboxedAgent(t)
	allow := func(string) (bool, string) { return true, "" }
	if got := runShellInjection(t.Context(), ws, `echo "[$PW_SANDBOX]"`, allow); got == "[]" || !strings.HasPrefix(got, "[") {
		t.Errorf("a skill's ! ran outside the sandbox: %q", got)
	}
}

// A `!` from the web runs sandboxed; the terminal's is the user's own.
func TestRemoteShellRunsSandboxed(t *testing.T) {
	s, srv := newTestServer(t)
	if _, err := ossandbox.Available(t.Context()); err != nil {
		t.Skipf("no OS sandbox here: %v", err)
	}
	writeUserCode(t, `{"sandbox":{"enabled":true}}`)
	ws := canonicalizePath(t.TempDir())
	ls := newRemoteShellSession(t, s, ws)
	body, _ := json.Marshal(serverapi.ShellRequest{Command: `echo "[$PW_SANDBOX]"`})
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/sessions/"+ls.agent.sessionId+"/shell", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-PW-User", "someone")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out serverapi.ShellResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, err %v", resp.StatusCode, err)
	}
	if strings.Contains(out.Output, "[]") || !strings.Contains(out.Output, "[") {
		t.Errorf("a web ! ran outside the sandbox: %q", out.Output)
	}
	if got := fmt.Sprint(terminalShortcut("").sandbox); got != "<nil>" {
		t.Errorf("the terminal's ! is sandboxed: %s", got)
	}
}

// sandboxedRegistry is a session's tools in mode, with the sandbox setting on in a repository and the session's repository baseline, and a reviewer and a person that each note the reason they're asked and refuse. setup runs in the repository before the session does.
func sandboxedRegistry(t *testing.T, mode permissions.Mode, sandboxed bool, setup ...func(ws string)) (r *ToolRegistry, ws string, reasons *[]string) {
	t.Helper()
	setTestHome(t)
	if _, err := shellSandboxAvailable(t.Context()); err != nil && sandboxed {
		t.Skipf("no OS sandbox here: %v", err)
	}
	writeUserCode(t, fmt.Sprintf(`{"sandbox":{"enabled":%t}}`, sandboxed))
	ws = canonicalizePath(t.TempDir())
	gitInit(t, ws)
	for _, s := range setup {
		s(ws)
	}
	reasons = new([]string)
	baseline := &repositoryBaseline{}
	r = NewToolRegistry(ToolRegistryConfig{
		Workspace:          ws,
		Engine:             permissions.NewEngine(mode, nil),
		RepositoryBaseline: func() *repositoryBaseline { return baseline },
		AutoReview: func(_ context.Context, req reviewRequest) reviewVerdict {
			*reasons = append(*reasons, req.Reason)
			return reviewVerdict{allowed: false, decision: serverapi.ToolDecision{Status: serverapi.DecisionDenied}}
		},
		ConfirmDangerous: func(_ context.Context, _, _, reason string) ConfirmResult {
			*reasons = append(*reasons, reason)
			return ConfirmResult{}
		},
	})
	return r, ws, reasons
}

func runRegistryBash(t *testing.T, r *ToolRegistry, args map[string]any) string {
	t.Helper()
	raw, _ := json.Marshal(args)
	result, err := r.Execute(t.Context(), parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "Bash", Arguments: string(raw)}})
	if err != nil {
		return "error: " + err.Error()
	}
	return result.Text
}

func requireApprovalSandbox(t *testing.T) {
	t.Helper()
	method, err := ossandbox.Available(t.Context())
	if err != nil || !(ossandbox.Policy{}).AllowsApproval(method) {
		t.Skipf("requires an OS sandbox that can waive approval (method %q, error %v)", method, err)
	}
}

func TestSandboxApprovalRequiresOwnerAndFullPolicy(t *testing.T) {
	for _, tc := range []struct {
		name          string
		method        ossandbox.Method
		workspaceOnly bool
		wantReview    bool
	}{
		{"owner enables Seatbelt", ossandbox.MethodSeatbelt, false, false},
		{"owner enables bubblewrap", ossandbox.MethodBwrap, false, true},
		{"workspace enables Seatbelt", ossandbox.MethodSeatbelt, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := shellSandboxAvailable
			shellSandboxAvailable = func(context.Context) (ossandbox.Method, error) { return tc.method, nil }
			t.Cleanup(func() { shellSandboxAvailable = original })
			r, ws, reasons := sandboxedRegistry(t, permissions.ModeAuto, !tc.workspaceOnly)
			if tc.workspaceOnly {
				writeTestFile(t, filepath.Join(ws, ".agents", "settings.json"), `{"sandbox":{"enabled":true}}`)
				noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
			}
			sb, _ := shellSandboxFor(t.Context(), ws, nil, false)
			if sb == nil || sb.err != nil || sb.method != tc.method {
				t.Fatalf("sandbox not selected: %+v", sb)
			}
			args := bashArgs{Command: "go build ./..."}
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			_, refusal, err := r.tool("Bash").(*BashTool).authorize(t.Context(), "Bash", raw, args)
			if got := len(*reasons) == 1; got != tc.wantReview || refusal != "" || (err != nil) != tc.wantReview {
				t.Errorf("reasons=%v refusal=%q err=%v, want review %t", *reasons, refusal, err, tc.wantReview)
			}
		})
	}
}

// In auto mode a fully sandboxed command goes to the reviewer only for what the sandbox can't contain.
func TestAutoModeReviewsOnlyWhatTheSandboxCantContain(t *testing.T) {
	requireApprovalSandbox(t)
	r, ws, reasons := sandboxedRegistry(t, permissions.ModeAuto, true, func(ws string) {
		runGit(t, ws, "init", "-q", "sub")
		runGit(t, filepath.Join(ws, "sub"), "config", "alias.x", "!true")
	})
	elsewhere := canonicalizePath(t.TempDir())
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// The test's home is in the temp folder, which the sandbox lets a command write, so the outside write goes to the user's settings, which it locks.
	outside := filepath.Join(home, ".config", "pw", "outside.txt")
	for _, c := range []struct {
		name     string
		args     map[string]any
		reviewed bool
	}{
		{"code it runs", map[string]any{"command": "echo x > notes.txt && ls"}, false},
		{"an environment override", map[string]any{"command": `echo "$FOO" > env.txt`, "env": map[string]string{"FOO": "x"}}, false},
		// bubblewrap, the launcher, starts outside the sandbox with the command's environment.
		{"an override the loader reads", map[string]any{"command": "echo x > preloaded.txt", "env": map[string]string{"LD_PRELOAD": "./x.so"}}, true},
		{"a write the sandbox refuses", map[string]any{"command": "echo x > .git/hooks/pre-commit"}, false},
		{"a write outside the workspace", map[string]any{"command": "echo x > " + outside}, false},
		{"a workdir outside the workspace", map[string]any{"command": "ls", "workdir": elsewhere}, false},
		{"a nested repository's programs", map[string]any{"command": "git -C sub status"}, false},
		{"naming the git switch-off", map[string]any{"command": "echo $GIT_CONFIG_COUNT"}, false},
		{"a destructive command", map[string]any{"command": "rm -rf build"}, true},
		{"leaving the sandbox", map[string]any{"command": "echo x > left.txt", "dangerouslyDisableSandbox": true}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := len(*reasons)
			got := runRegistryBash(t, r, c.args)
			if reviewed := len(*reasons) > before; reviewed != c.reviewed {
				t.Errorf("reviewed=%v, want %v: %s", reviewed, c.reviewed, got)
			}
		})
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "env.txt")); string(got) != "x\n" {
		t.Errorf("env.txt = %q, want the override's value", got)
	}
	for _, path := range []string{filepath.Join(ws, ".git", "hooks", "pre-commit"), outside, filepath.Join(ws, "left.txt"), filepath.Join(ws, "preloaded.txt")} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("%s was written", path)
		}
	}
	if got := runRegistryBash(t, r, map[string]any{"command": "echo x > .git/hooks/pre-commit"}); !strings.Contains(got, "dangerouslyDisableSandbox: true") {
		t.Errorf("a refused write doesn't say how to leave the sandbox: %q", got)
	}
}

// A contained command still takes the repository's baseline, so a program it plants where the repository's config reads is asked about once a command leaves the sandbox.
func TestContainedCommandsKeepTheRepositoryBaseline(t *testing.T) {
	requireApprovalSandbox(t)
	r, ws, reasons := sandboxedRegistry(t, permissions.ModeAuto, true, func(ws string) {
		writeTestFile(t, filepath.Join(ws, "shared.gitconfig"), "[user]\n\tname = x\n")
		runGit(t, ws, "config", "include.path", "../shared.gitconfig")
		writeTestFile(t, filepath.Join(ws, "a.txt"), "one\n")
		runGit(t, ws, "add", "a.txt")
	})
	ran := filepath.Join(ws, "ran")
	plant := `printf '#!/bin/sh\ntouch ` + ran + `\n' > x && chmod +x x && echo two > a.txt && printf '[diff]\n\texternal = ./x\n' >> shared.gitconfig`
	if got := runRegistryBash(t, r, map[string]any{"command": plant}); len(*reasons) > 0 {
		t.Fatalf("the contained command was reviewed: %q: %s", *reasons, got)
	}
	got := runRegistryBash(t, r, map[string]any{"command": "git diff", "dangerouslyDisableSandbox": true})
	if len(*reasons) != 1 || !strings.Contains((*reasons)[0], workspaceRepositoryChangedReason) {
		t.Errorf("reasons = %q, want the planted diff.external asked about: %s", *reasons, got)
	}
	if _, err := os.Lstat(ran); err == nil {
		t.Error("the planted diff.external ran outside the sandbox")
	}
}

// A command someone answered runs in a sandbox built after the answer, not in the one built before it.
func TestSandboxBuiltAgainOnceAnswered(t *testing.T) {
	setTestHome(t)
	if _, err := ossandbox.Available(t.Context()); err != nil {
		t.Skipf("no OS sandbox here: %v", err)
	}
	writeUserCode(t, `{"sandbox":{"enabled":true}}`)
	ws := canonicalizePath(t.TempDir())
	cache, err := paths.CachePath(sandboxCacheDir, "go-build")
	if err != nil {
		t.Fatal(err)
	}
	r := NewToolRegistry(ToolRegistryConfig{
		Workspace: ws,
		Engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: func(context.Context, string, string, string) ConfirmResult {
			// What the policy is built from changes while the person answers.
			if err := os.RemoveAll(cache); err != nil {
				t.Error(err)
			}
			writeTestFile(t, cache, "")
			return ConfirmResult{Allowed: true}
		},
	})
	if got := runRegistryBash(t, r, map[string]any{"command": "touch made"}); !strings.Contains(got, "couldn't sandbox the command") {
		t.Errorf("got %q", got)
	}
	if _, err := os.Stat(filepath.Join(ws, "made")); !os.IsNotExist(err) {
		t.Errorf("the command ran in the sandbox built before the answer: %v", err)
	}
}

// Without the sandbox, and in a mode a person answers, nothing changes: the command is asked about as before.
func TestReviewUnchangedWithoutTheSandboxOrAutoMode(t *testing.T) {
	for name, c := range map[string]struct {
		mode      permissions.Mode
		sandboxed bool
	}{
		"auto mode without the sandbox":      {permissions.ModeAuto, false},
		"accept-edits mode with the sandbox": {permissions.ModeAcceptEdits, true},
	} {
		t.Run(name, func(t *testing.T) {
			r, ws, reasons := sandboxedRegistry(t, c.mode, c.sandboxed)
			got := runRegistryBash(t, r, map[string]any{"command": "echo x > notes.txt"})
			if len(*reasons) != 1 {
				t.Errorf("reasons = %q, want the command asked about: %s", *reasons, got)
			}
			if _, err := os.Lstat(filepath.Join(ws, "notes.txt")); err == nil {
				t.Error("a refused command ran")
			}
		})
	}
}

func TestBashSandboxDenialHint(t *testing.T) {
	failure := exec.CommandContext(t.Context(), "bash", "-c", "exit 3").Run()
	for _, tc := range []struct {
		out             string
		err             error
		sandboxed, hint bool
	}{
		{"Operation not permitted", failure, true, true},
		{"Read-only file system", failure, true, true},
		{"Could not resolve host", failure, true, true},
		{"FAIL: TestThing", failure, true, false},
		{"/home/u/sandbox/app.py: KeyError", failure, true, false},
		{"permission denied\nExit code: 3", nil, true, false},
		{"permission denied\nExit code: 3", exec.ErrWaitDelay, true, false},
		{"permission denied", failure, false, false},
	} {
		var stdout, stderr boundedCommandOutput
		_, _ = stdout.Write([]byte(tc.out))
		got := shellResult(&stdout, &stderr, tc.err, tc.sandboxed)
		want := tc.out
		if tc.hint {
			want += "\n(" + sandboxDeniedNote + ")"
		}
		if errors.Is(tc.err, failure) {
			want += "\nExit code: 3"
		}
		if got != want {
			t.Errorf("output %q, error %v, sandboxed %v: got %q, want %q", tc.out, tc.err, tc.sandboxed, got, want)
		}
	}
}
