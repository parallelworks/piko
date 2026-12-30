package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/ossandbox"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// stubSandboxProbe returns how many times a command asked for the sandbox.
func stubSandboxProbe(t *testing.T, method ossandbox.Method, err error) *int {
	t.Helper()
	old := shellSandboxAvailable
	probes := new(int)
	shellSandboxAvailable = func(context.Context) (ossandbox.Method, error) {
		*probes++
		return method, err
	}
	t.Cleanup(func() { shellSandboxAvailable = old })
	return probes
}

func TestSandboxModeBuildApproval(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		method                           ossandbox.Method
		mode                             permissions.Mode
		owner                            string
		workspace, leave, asked, wrapped bool
	}{
		{"auto default", ossandbox.MethodSeatbelt, permissions.ModeAuto, `{}`, false, false, false, true},
		{"auto off", ossandbox.MethodSeatbelt, permissions.ModeAuto, `{"enabled":false}`, false, false, true, false},
		{"auto leaves sandbox", ossandbox.MethodSeatbelt, permissions.ModeAuto, `{}`, false, true, true, false},
		{"auto workspace-only", ossandbox.MethodSeatbelt, permissions.ModeAuto, `{"enabled":false}`, true, false, true, true},
		{"accept-edits default", ossandbox.MethodSeatbelt, permissions.ModeAcceptEdits, `{}`, false, false, true, false},
		{"accept-edits enabled", ossandbox.MethodSeatbelt, permissions.ModeAcceptEdits, `{"enabled":true}`, false, false, false, true},
		{"accept-edits leaves sandbox", ossandbox.MethodSeatbelt, permissions.ModeAcceptEdits, `{"enabled":true}`, false, true, true, false},
		{"accept-edits workspace-only", ossandbox.MethodSeatbelt, permissions.ModeAcceptEdits, `{}`, true, false, true, true},
		{"accept-edits host loopback", ossandbox.MethodSeatbelt, permissions.ModeAcceptEdits, `{"enabled":true,"allowLocalhost":true}`, false, false, true, true},
		{"auto host loopback", ossandbox.MethodSeatbelt, permissions.ModeAuto, `{"allowLocalhost":true}`, false, false, true, true},
		{"bypass stays outside", ossandbox.MethodSeatbelt, permissions.ModeBypass, `{"enabled":true}`, false, false, false, false},
		{"auto bubblewrap", ossandbox.MethodBwrap, permissions.ModeAuto, `{}`, false, false, true, true},
		{"accept-edits bubblewrap", ossandbox.MethodBwrap, permissions.ModeAcceptEdits, `{"enabled":true}`, false, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			ws := fspath.Canonicalize(t.TempDir())
			stubSandboxProbe(t, tc.method, nil)
			writeUserCode(t, `{"sandbox":`+tc.owner+`}`)
			if tc.workspace {
				testhome.WriteFile(t, filepath.Join(ws, ".agents", "settings.json"), `{"sandbox":{"enabled":true}}`)
				noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
			}
			engine := permissions.NewEngine(tc.mode, nil)
			var asks int
			check := func(reason string) {
				asks++
				if reason != permissions.ShellConfirmReason {
					t.Errorf("ordinary build asked about %q", reason)
				}
			}
			bash := &BashTool{workspace: ws, engine: engine, review: &approval.Reviewer{Engine: engine, Review: func(_ context.Context, r approval.Request) approval.Verdict {
				check(r.Reason)
				return approval.Verdict{Allowed: true}
			}}, ConfirmDangerous: func(_ context.Context, _, _, reason string) approval.Answer {
				check(reason)
				return approval.Answer{Allowed: true}
			}}
			args := bashArgs{Command: "go build ./...", DangerouslyDisableSandbox: &tc.leave}
			raw, _ := json.Marshal(args)
			for _, name := range []string{"Bash", "Monitor"} {
				asks = 0
				call, refused, err := bash.authorize(t.Context(), name, raw, args)
				if err != nil || refused != "" || (asks == 1) != tc.asked || asks > 1 || (call.sandbox != nil) != tc.wrapped {
					t.Errorf("%s: asks=%d wrapped=%v refused=%q err=%v", name, asks, call.sandbox != nil, refused, err)
				}
				if call.sandbox != nil && call.sandbox.method != tc.method {
					t.Errorf("%s: authorized sandbox = %q, want %q", name, call.sandbox.method, tc.method)
				}
			}
		})
	}
}

// A remote turn may name piko only in a sandbox that keeps the command from the daemon, whoever turned that sandbox on.
func TestSandboxModeRemotePiko(t *testing.T) {
	for _, tc := range []struct {
		name             string
		method           ossandbox.Method
		mode             permissions.Mode
		owner            string
		workspace, leave bool
		probeErr         error
		refused          bool
	}{
		{"auto default", ossandbox.MethodSeatbelt, permissions.ModeAuto, `{}`, false, false, nil, false},
		{"accept-edits enabled", ossandbox.MethodSeatbelt, permissions.ModeAcceptEdits, `{"enabled":true}`, false, false, nil, false},
		{"workspace-only", ossandbox.MethodSeatbelt, permissions.ModeAcceptEdits, `{}`, true, false, nil, false},
		{"leaves sandbox", ossandbox.MethodSeatbelt, permissions.ModeAuto, `{}`, false, true, nil, true},
		{"sandbox off", ossandbox.MethodSeatbelt, permissions.ModeAuto, `{"enabled":false}`, false, false, nil, true},
		{"host loopback", ossandbox.MethodSeatbelt, permissions.ModeAuto, `{"allowLocalhost":true}`, false, false, nil, true},
		{"bypass", ossandbox.MethodSeatbelt, permissions.ModeBypass, `{"enabled":true}`, false, false, nil, true},
		{"partial sandbox", ossandbox.MethodBwrap, permissions.ModeAuto, `{}`, false, false, nil, true},
		{"sandbox failed", "", permissions.ModeAuto, `{}`, false, false, errors.New("unexpected probe failure"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			ws := fspath.Canonicalize(t.TempDir())
			stubSandboxProbe(t, tc.method, tc.probeErr)
			writeUserCode(t, `{"sandbox":`+tc.owner+`}`)
			if tc.workspace {
				testhome.WriteFile(t, filepath.Join(ws, ".agents", "settings.json"), `{"sandbox":{"enabled":true}}`)
				noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
			}
			engine := permissions.NewEngine(tc.mode, nil)
			engine.SetRemoteCeiling(tc.mode)
			engine.SetRemoteTurn(true)
			bash := &BashTool{workspace: ws, engine: engine, review: &approval.Reviewer{Engine: engine, Review: func(context.Context, approval.Request) approval.Verdict {
				return approval.Verdict{Allowed: true}
			}}, ConfirmDangerous: func(context.Context, string, string, string) approval.Answer {
				return approval.Answer{Allowed: true}
			}}
			args := bashArgs{Command: "piko -p x", DangerouslyDisableSandbox: &tc.leave}
			raw, _ := json.Marshal(args)
			for _, name := range []string{"Bash", "Monitor"} {
				call, refused, err := bash.authorize(t.Context(), name, raw, args)
				if err != nil || strings.Contains(refused, pathguard.RemoteSessionRefusal) != tc.refused || !tc.refused && (refused != "" || !call.sandbox.confines()) {
					t.Errorf("%s: refused=%q sandbox=%+v err=%v, want refused %t", name, refused, call.sandbox, err, tc.refused)
				}
			}
		})
	}
}

func TestSandboxModeUnavailableBuildReview(t *testing.T) {
	setTestHome(t)
	writeUserCode(t, `{"sandbox":{"enabled":true}}`)
	probes := stubSandboxProbe(t, "", fmt.Errorf("test sandbox unavailable: %w", ossandbox.ErrUnavailable))
	engine := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	asks := 0
	bash := &BashTool{
		workspace: t.TempDir(), engine: engine,
		ConfirmDangerous: func(_ context.Context, _, _, reason string) approval.Answer {
			asks++
			if reason != permissions.ShellConfirmReason {
				t.Errorf("unexpected reason: %q", reason)
			}
			return approval.Answer{Allowed: true}
		},
	}
	args := bashArgs{Command: "go build ./..."}
	raw, _ := json.Marshal(args)
	for _, mode := range []permissions.Mode{permissions.ModeAcceptEdits, permissions.ModeBypass} {
		engine.SetMode(mode)
		call, refused, err := bash.authorize(t.Context(), "Bash", raw, args)
		if err != nil || refused != "" || call.sandbox != nil || (call.unsandboxed != "") != (mode == permissions.ModeAcceptEdits) || *probes != 1 || asks != 1 {
			t.Errorf("%s: probes=%d asks=%d wrapped=%v note=%q refused=%q err=%v", mode, *probes, asks, call.sandbox != nil, call.unsandboxed, refused, err)
		}
	}
}

// A host without a sandbox notes it only for the sandbox someone asked for; auto's default runs as before.
func TestSandboxModeUnavailableNotesOnlyARequestedSandbox(t *testing.T) {
	for _, tc := range []struct {
		name, owner string
		note        bool
	}{
		{"auto default", `{}`, false},
		{"owner enabled", `{"enabled":true}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			writeUserCode(t, `{"sandbox":`+tc.owner+`}`)
			probes := stubSandboxProbe(t, "", fmt.Errorf("test sandbox unavailable: %w", ossandbox.ErrUnavailable))
			sb, note := shellSandboxFor(t.Context(), t.TempDir(), nil, shellOrigin{mode: permissions.ModeAuto}, false)
			if sb != nil || *probes != 1 || (note != "") != tc.note {
				t.Errorf("sandbox=%v probes=%d note=%q, want a note %t", sb, *probes, note, tc.note)
			}
		})
	}
}

// The policy's own limits are ossandbox's TestPolicyAllowsApproval; this covers what the wrapper adds.
func TestSandboxModeApprovalNeedsTheOwnersBuiltSandbox(t *testing.T) {
	for _, tc := range []struct {
		name string
		sb   *shellSandbox
		ok   bool
	}{
		{"none", nil, false},
		{"owner's Seatbelt", &shellSandbox{method: ossandbox.MethodSeatbelt, ownerAllowsApproval: true}, true},
		{"workspace's only", &shellSandbox{method: ossandbox.MethodSeatbelt}, false},
		{"policy not built", &shellSandbox{method: ossandbox.MethodSeatbelt, ownerAllowsApproval: true, err: errors.New("no policy")}, false},
		{"backend can't approve", &shellSandbox{method: ossandbox.MethodBwrap, ownerAllowsApproval: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.sb.allowsApproval(); got != tc.ok {
				t.Errorf("allowsApproval() = %v, want %v", got, tc.ok)
			}
		})
	}
}

func TestSandboxModeDescriptionsFollowSessionAndChild(t *testing.T) {
	s, _ := newTestServer(t)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m", PermissionMode: "auto"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	check := func(tool ToolImpl, want bool) {
		t.Helper()
		if got := strings.Contains(tool.Description(), "dangerouslyDisableSandbox"); got != want {
			t.Errorf("%s describes sandbox = %v, want %v", tool.Name(), got, want)
		}
	}
	for _, name := range []string{"Bash", "Monitor"} {
		check(ls.agent.Tools().tool(name), true)
	}
	ls.agent.SetPermissionMode(t.Context(), permissions.ModeAcceptEdits)
	check(ls.agent.Tools().tool("Bash"), false)
	ls.agent.SetPermissionMode(t.Context(), permissions.ModeAuto)
	if settings.LoadCode().Sandbox != nil {
		t.Fatal("changing modes wrote a sandbox setting")
	}
	// Re-adoption must use the saved session mode rather than the latest user default.
	ls.agent.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "hello"})
	noSaveErr(t, settings.SaveCodePermissionMode("accept-edits"))
	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	if s.get(id) != nil {
		t.Fatal("session wasn't evicted")
	}
	ls, err = s.ensureLive(id, "", false)
	if err != nil {
		t.Fatal(err)
	}
	check(ls.agent.Tools().tool("Monitor"), true)
	child := permissions.NewEngine(permissions.ModeAuto, nil)
	child.Follow(ls.agent.engine, permissions.ModeAuto)
	child.SetRemoteTurn(true)
	bash := &BashTool{engine: child, workspace: ls.agent.cwd()}
	monitor := &MonitorTool{bash: bash}
	ls.agent.engine.SetRemoteCeiling(permissions.ModeAcceptEdits)
	check(monitor, false)
	ls.agent.engine.SetRemoteCeiling(permissions.ModeAuto)
	check(monitor, true)
	child.SetMode(permissions.ModeReadOnly)
	check(bash, false)
}

func TestSandboxModePreloadUsesExplicitOrigin(t *testing.T) {
	setTestHome(t)
	probes := stubSandboxProbe(t, "", fmt.Errorf("test sandbox unavailable: %w", ossandbox.ErrUnavailable))
	ws := t.TempDir()
	engine := permissions.NewEngine(permissions.ModeAuto, nil)
	engine.SetRemoteTurn(true)
	engine.SetRemoteCeiling(permissions.ModeReadOnly)
	skill := skilldef.Skill{Name: "note", Source: skilldef.SourceUser, Body: "!`pwd`"}
	for _, tc := range []struct {
		remote      bool
		ceiling     permissions.Mode
		wantSandbox bool
	}{
		{false, permissions.ModeReadOnly, true},
		{true, permissions.ModeReadOnly, false},
		{true, permissions.ModeAuto, true},
	} {
		*probes = 0
		got := skillPreloadPrompt(t.Context(), engine, ws, false, nil, skill, tc.remote, tc.ceiling, nil)
		if !strings.Contains(got, ws) || (*probes > 0) != tc.wantSandbox {
			t.Errorf("remote=%t ceiling=%s: prompt = %q", tc.remote, tc.ceiling, got)
		}
	}
}

func TestSandboxModeWebShortcutUsesOwnerCeiling(t *testing.T) {
	s, _ := newTestServer(t)
	writeUserCode(t, `{"remoteControl":{"maxPermissionMode":"auto"}}`)
	probes := stubSandboxProbe(t, "", fmt.Errorf("test sandbox unavailable: %w", ossandbox.ErrUnavailable))
	ls := newRemoteShellSession(t, s, t.TempDir())
	ls.agent.engine.SetMode(permissions.ModeAuto)
	ls.agent.engine.SetRemoteTurn(true)
	ls.agent.engine.SetRemoteCeiling(permissions.ModeReadOnly)
	out, _, err := ls.runRemoteShell("echo hello")
	if err != nil || strings.TrimSpace(out.Output) != "hello" || *probes != 1 {
		t.Errorf("web shortcut: output=%q probes=%d err=%v", out.Output, *probes, err)
	}
	ls.agent.engine.SetMode(permissions.ModeBypass)
	writeUserCode(t, `{"sandbox":{"enabled":true},"remoteControl":{"shell":true,"maxPermissionMode":"bypass-permissions"}}`)
	out, _, err = ls.runRemoteShell("echo hello")
	if err != nil || strings.TrimSpace(out.Output) != "hello" || *probes != 1 {
		t.Errorf("web bypass: output=%q probes=%d err=%v", out.Output, *probes, err)
	}
}

func TestSandboxModeKeepsDenyAndHookAsk(t *testing.T) {
	setTestHome(t)
	writeUserCode(t, `{"sandbox":{"enabled":true}}`)
	stubSandboxProbe(t, ossandbox.MethodSeatbelt, nil)
	agent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	t.Cleanup(func() { agent.Close(t.Context()) })
	agent.AttachHooks(decisionHooks(t, "PreToolUse", "ask"))
	asks := 0
	agent.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer { asks++; return approval.Answer{} }, nil, nil)
	for _, name := range []string{"Bash", "Monitor"} {
		agent.engine.SetRules(nil)
		args := map[string]any{"command": "go build ./...", "description": "build"}
		asks = 0
		got := callTool(t, agent, name, args)
		if asks != 1 {
			t.Errorf("%s: hook did not ask exactly once: %q", name, got)
		}
		agent.engine.SetRules([]permissions.Rule{denyRule("Bash(go build:*)")})
		got = callTool(t, agent, name, args)
		if asks != 1 || !strings.Contains(got, "denied") {
			t.Errorf("%s: deny rule didn't refuse ahead of hook: %q", name, got)
		}
	}
}
