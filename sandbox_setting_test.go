package code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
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
		"off by default":                     {enabled: false, localhost: true},
		"the user's":                         {user: `{"enabled":true}`, enabled: true, localhost: true},
		"a workspace turns it on":            {workspace: `{"enabled":true}`, enabled: true, localhost: true},
		"a workspace can't turn it off":      {user: `{"enabled":true}`, workspace: `{"enabled":false}`, enabled: true, localhost: true},
		"a workspace closes loopback":        {user: `{"enabled":true}`, workspace: `{"allowLocalhost":false}`, enabled: true, localhost: false},
		"a workspace can't reopen loopback":  {user: `{"enabled":true,"allowLocalhost":false}`, workspace: `{"allowLocalhost":true}`, enabled: true, localhost: false},
		"a workspace closes it on its own":   {workspace: `{"enabled":true,"allowLocalhost":false}`, enabled: true, localhost: false},
		"the user's off stays off with none": {user: `{"enabled":false}`, enabled: false, localhost: true},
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
