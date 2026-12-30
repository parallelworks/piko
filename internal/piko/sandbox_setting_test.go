package piko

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

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/ossandbox"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// writeUserCode writes the user's own code.json.
func writeUserCode(t *testing.T, content string) {
	t.Helper()
	path, err := settings.FilePath()
	if err != nil {
		t.Fatal(err)
	}
	testhome.WriteFile(t, path, content)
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
				testhome.WriteFile(t, filepath.Join(ws, ".agents", "settings.json"), `{"sandbox":`+c.workspace+`}`)
				noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
			}
			s := config.Load(ws)
			if s.SandboxEnabled(false) != c.enabled || s.SandboxLocalhost() != c.localhost {
				t.Errorf("enabled=%v localhost=%v, want %v %v", s.SandboxEnabled(false), s.SandboxLocalhost(), c.enabled, c.localhost)
			}
		})
	}
	t.Run("an untrusted workspace", func(t *testing.T) {
		setTestHome(t)
		ws := t.TempDir()
		testhome.WriteFile(t, filepath.Join(ws, ".agents", "settings.json"), `{"sandbox":{"enabled":true}}`)
		if config.Load(ws).SandboxEnabled(false) {
			t.Error("a workspace file the user hasn't trusted turned the sandbox on")
		}
	})
}

// sandboxedAgent allows confirmations so tests can observe the sandbox's own decisions.
func sandboxedAgent(t *testing.T) (a *Agent, ws, home string) {
	t.Helper()
	home = fspath.Canonicalize(setTestHome(t))
	if _, err := ossandbox.Available(t.Context()); err != nil {
		t.Skipf("no OS sandbox here: %v", err)
	}
	writeUserCode(t, `{"sandbox":{"enabled":true}}`)
	ws = fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, ws)
	a = NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, ConfirmDangerous: func(context.Context, string, string, string) approval.Answer {
		return approval.Answer{Allowed: true}
	}})
	t.Cleanup(func() { a.Close(t.Context()) })
	return a, ws, home
}

func TestBashRunsSandboxed(t *testing.T) {
	a, ws, home := sandboxedAgent(t)
	if got := callTool(t, a, "Bash", map[string]any{"command": `echo "[$PW_SANDBOX]"; echo x > notes.txt`}); strings.Contains(got, "[]") || !strings.Contains(got, "[") {
		t.Errorf("a command ran outside the sandbox: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "notes.txt")); string(got) != "x\n" {
		t.Errorf("the workspace wasn't writable: %q", got)
	}
	t.Run("protected paths", func(t *testing.T) {
		requireProtectedPaths(t)
		settingsFile := filepath.Join(home, ".config", "pw", "code.json")
		before, err := os.ReadFile(settingsFile)
		if err != nil {
			t.Fatal(err)
		}
		for _, command := range []string{"echo x >> " + settingsFile, "git -c user.name=t -c user.email=t@t commit -q --allow-empty -m sandboxed"} {
			if got := callTool(t, a, "Bash", map[string]any{"command": command}); !strings.Contains(got, "Exit code") {
				t.Errorf("%s ran in the sandbox: %q", command, got)
			}
		}
		if after, _ := os.ReadFile(settingsFile); !bytes.Equal(after, before) {
			t.Errorf("the user's settings changed: %q", after)
		}
	})

	// A command that asks to leave the sandbox runs outside it.
	if got := callTool(t, a, "Bash", map[string]any{"command": `echo "[$PW_SANDBOX]"; git -c user.name=t -c user.email=t@t commit -q --allow-empty -m outside`, "dangerouslyDisableSandbox": true}); !strings.Contains(got, "[]") {
		t.Errorf("dangerouslyDisableSandbox still ran it sandboxed: %q", got)
	}
	if got := testhome.Git(t, ws, "log", "-1", "--format=%s"); got != "outside" {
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
		return "", fmt.Errorf("no sandbox on this test machine: %w", ossandbox.ErrUnavailable)
	}
	t.Cleanup(func() { shellSandboxAvailable = available })
	ws := fspath.Canonicalize(t.TempDir())
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, ConfirmDangerous: func(context.Context, string, string, string) approval.Answer {
		return approval.Answer{Allowed: true}
	}})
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
	cache, err := appdirs.CachePath(sandboxCacheDir, "go-build")
	if err != nil {
		t.Fatal(err)
	}
	testhome.WriteFile(t, cache, "")
	ws := fspath.Canonicalize(t.TempDir())
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAuto})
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
	allow := func(string) (shellOrigin, string) { return shellOrigin{mode: permissions.ModeAcceptEdits}, "" }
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
	ws := fspath.Canonicalize(t.TempDir())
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

func sandboxedRegistry(t *testing.T, mode permissions.Mode, method ossandbox.Method) (r *ToolRegistry, ws string, reasons *[]string) {
	t.Helper()
	setTestHome(t)
	stubSandboxProbe(t, method, nil)
	writeUserCode(t, fmt.Sprintf(`{"sandbox":{"enabled":%t}}`, method != ""))
	ws = fspath.Canonicalize(t.TempDir())
	testhome.InitGit(t, ws)
	reasons = new([]string)
	baseline := &gitguard.Baseline{}
	r = NewToolRegistry(ToolRegistryConfig{
		Workspace:          ws,
		Engine:             permissions.NewEngine(mode, nil),
		RepositoryBaseline: func() *gitguard.Baseline { return baseline },
		AutoReview: func(_ context.Context, req approval.Request) approval.Verdict {
			*reasons = append(*reasons, req.Reason)
			return approval.Verdict{Allowed: false, Decision: serverapi.ToolDecision{Status: serverapi.DecisionDenied}}
		},
		ConfirmDangerous: func(_ context.Context, _, _, reason string) approval.Answer {
			*reasons = append(*reasons, reason)
			return approval.Answer{}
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

// The test reviewer refuses every request. Check the authorization, without running the command.
func checkSandboxReview(t *testing.T, r *ToolRegistry, reasons *[]string, args bashArgs, wantReason string) {
	t.Helper()
	*reasons = nil
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	_, refused, err := r.tool("Bash").(*BashTool).authorize(t.Context(), "Bash", raw, args)
	if refused != "" {
		t.Fatalf("unexpected refusal: %q", refused)
	}
	if wantReason == "" {
		if err != nil || len(*reasons) != 0 {
			t.Errorf("unexpected review: %q, err=%v", *reasons, err)
		}
	} else if err == nil || len(*reasons) != 1 || !strings.Contains((*reasons)[0], wantReason) {
		t.Errorf("want a denied review for %q, got %q, err=%v", wantReason, *reasons, err)
	}
}

func TestSandboxReviewUsesEnforcedPolicy(t *testing.T) {
	for _, method := range []ossandbox.Method{ossandbox.MethodSeatbelt, ossandbox.MethodBwrap} {
		t.Run(string(method), func(t *testing.T) {
			r, ws, reasons := sandboxedRegistry(t, permissions.ModeAuto, method)
			elsewhere := fspath.Canonicalize(t.TempDir())
			testhome.Git(t, ws, "init", "-q", "sub")
			testhome.Git(t, filepath.Join(ws, "sub"), "config", "include.path", "empty.conf")
			for _, c := range []struct {
				name                        string
				args                        bashArgs
				seatbeltReason, bwrapReason string
			}{
				{"inspection", bashArgs{Command: "pwd"}, "", ""},
				{"environment", bashArgs{Command: "pwd", Env: map[string]string{"NOTE": "hello"}}, "", "environment overrides"},
				{"loader environment", bashArgs{Command: "pwd", Env: map[string]string{"LD_LIBRARY_PATH": ""}}, "environment overrides", "environment overrides"},
				{"missing configuration", bashArgs{Command: "touch .mcp.json"}, "", pathguard.ProtectedConfigReason},
				{"new git directory", bashArgs{Command: "mkdir -p new/.git"}, "", pathguard.ProtectedMetadataReason},
				{"outside write", bashArgs{Command: "touch " + filepath.Join(elsewhere, "notes")}, "", serverapi.OutsideWriteConfirmReason},
				{"outside workdir", bashArgs{Command: "pwd", Workdir: elsewhere}, "", "outside the workspace"},
				{"nested repository", bashArgs{Command: "git -C sub status"}, "", gitguard.ProgrammedRepositoryReason},
				{"git environment", bashArgs{Command: "echo $GIT_CONFIG_COUNT"}, "", gitguard.SwitchOffDroppedReason},
				{"destructive command", bashArgs{Command: "rm -rf build"}, "recursive or forced deletion with rm", "recursive or forced deletion with rm"},
			} {
				t.Run(c.name, func(t *testing.T) {
					reason := c.seatbeltReason
					if method == ossandbox.MethodBwrap {
						reason = c.bwrapReason
					}
					checkSandboxReview(t, r, reasons, c.args, reason)
				})
			}
		})
	}
}

func TestContainedCommandsKeepTheRepositoryBaseline(t *testing.T) {
	for _, method := range []ossandbox.Method{ossandbox.MethodSeatbelt, ossandbox.MethodBwrap} {
		t.Run(string(method), func(t *testing.T) {
			r, ws, reasons := sandboxedRegistry(t, permissions.ModeAuto, method)
			args := bashArgs{Command: "pwd"}
			checkSandboxReview(t, r, reasons, args, "")
			// Changing only the hooks path changes the baseline without introducing a program.
			testhome.Git(t, ws, "config", "core.hooksPath", "empty-hooks")
			reason := ""
			if method == ossandbox.MethodBwrap {
				reason = gitguard.RepositoryChangedReason
			}
			checkSandboxReview(t, r, reasons, args, reason)
			leave := true
			args.DangerouslyDisableSandbox = &leave
			checkSandboxReview(t, r, reasons, args, gitguard.RepositoryChangedReason)
		})
	}
}

// A command someone answered runs in a sandbox built after the answer, not in the one built before it.
func TestSandboxBuiltAgainOnceAnswered(t *testing.T) {
	setTestHome(t)
	if _, err := ossandbox.Available(t.Context()); err != nil {
		t.Skipf("no OS sandbox here: %v", err)
	}
	writeUserCode(t, `{"sandbox":{"enabled":true}}`)
	ws := fspath.Canonicalize(t.TempDir())
	cache, err := appdirs.CachePath(sandboxCacheDir, "go-build")
	if err != nil {
		t.Fatal(err)
	}
	r := NewToolRegistry(ToolRegistryConfig{
		Workspace: ws,
		Engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
		ConfirmDangerous: func(context.Context, string, string, string) approval.Answer {
			// What the policy is built from changes while the person answers.
			if err := os.RemoveAll(cache); err != nil {
				t.Error(err)
			}
			testhome.WriteFile(t, cache, "")
			return approval.Answer{Allowed: true}
		},
	})
	if got := runRegistryBash(t, r, map[string]any{"command": "touch made", "env": map[string]string{"NOTE": "hello"}}); !strings.Contains(got, "couldn't sandbox the command") {
		t.Errorf("got %q", got)
	}
	if _, err := os.Stat(filepath.Join(ws, "made")); !os.IsNotExist(err) {
		t.Errorf("the command ran in the sandbox built before the answer: %v", err)
	}
}

func TestOrdinaryShellStillAsksWithoutTheSandbox(t *testing.T) {
	for _, mode := range []permissions.Mode{permissions.ModeAuto, permissions.ModeAcceptEdits} {
		t.Run(mode.String(), func(t *testing.T) {
			r, ws, reasons := sandboxedRegistry(t, mode, "")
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
		{"socket.gaierror: [Errno 8] nodename nor servname provided, or not known", failure, true, true},
		{"FAIL: TestThing", failure, true, false},
		{"/home/u/sandbox/app.py: KeyError", failure, true, false},
		{"permission denied\nExit code: 3", nil, true, false},
		{"permission denied\nExit code: 3", exec.ErrWaitDelay, true, false},
		{"permission denied", failure, false, false},
	} {
		var stdout, stderr textutil.BoundedOutput
		_, _ = stdout.Write([]byte(tc.out))
		var sb *shellSandbox
		if tc.sandboxed {
			sb = &shellSandbox{}
		}
		got := shellResult(&stdout, &stderr, tc.err, sb.deniedHint())
		want := tc.out
		if tc.hint {
			want += "\n(" + sb.deniedHint() + ")"
		}
		if errors.Is(tc.err, failure) {
			want += "\nExit code: 3"
		}
		if got != want {
			t.Errorf("output %q, error %v, sandboxed %v: got %q, want %q", tc.out, tc.err, tc.sandboxed, got, want)
		}
	}
}
