package code

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/ossandbox"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
)

func TestRequiredSandboxSelection(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		sandbox                            string
		mode                               permissions.Mode
		remote, leave                      bool
		method                             ossandbox.Method
		probeErr                           error
		wantError                          string
		wantOutside, wantOff, wantApproval bool
	}{
		{name: "strict outside auto", sandbox: `{"required":true,"allowLocalhost":true}`, mode: permissions.ModeAcceptEdits, method: ossandbox.MethodSeatbelt},
		{name: "strict in auto", sandbox: `{"required":true}`, mode: permissions.ModeAuto, method: ossandbox.MethodSeatbelt, wantApproval: true},
		{name: "remote only local", sandbox: `{"requireFullForWeb":true}`, mode: permissions.ModeAcceptEdits, wantOff: true},
		{name: "remote only remote", sandbox: `{"requireFullForWeb":true}`, mode: permissions.ModeReadOnly, remote: true, method: ossandbox.MethodSeccomp, wantError: "only partial"},
		{name: "strict bwrap", sandbox: `{"required":true}`, mode: permissions.ModeAuto, method: ossandbox.MethodBwrap, wantError: "only partial"},
		{name: "strict landlock", sandbox: `{"required":true}`, mode: permissions.ModeAuto, method: ossandbox.MethodLandlock, wantError: "only partial"},
		{name: "strict unavailable", sandbox: `{"required":true}`, mode: permissions.ModeAuto, probeErr: ossandbox.ErrUnavailable, wantError: "full sandbox protection is required"},
		{name: "non-strict unavailable", sandbox: `{}`, mode: permissions.ModeAuto, probeErr: ossandbox.ErrUnavailable, wantOutside: true},
		{name: "probe failure", sandbox: `{}`, mode: permissions.ModeAuto, probeErr: errors.New("unexpected probe failure"), wantError: "unexpected probe failure"},
		{name: "explicit opt out", sandbox: `{"required":true,"enabled":false}`, mode: permissions.ModeAuto, wantError: "enabled is false"},
		{name: "leave", sandbox: `{"required":true}`, mode: permissions.ModeAuto, leave: true, wantError: "leaving the sandbox"},
		{name: "bypass", sandbox: `{"required":true}`, mode: permissions.ModeBypass, wantError: "bypasses the sandbox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s settings.CodeSettings
			if err := json.Unmarshal([]byte(`{"sandbox":`+tc.sandbox+`}`), &s); err != nil {
				t.Fatal(err)
			}
			stubSandboxProbe(t, tc.method, tc.probeErr)
			sb, outside := selectShellSandbox(t.Context(), s, shellOrigin{mode: tc.mode, remote: tc.remote}, tc.leave)
			if (outside != "") != tc.wantOutside || (sb == nil) != (tc.wantOff || tc.wantOutside) {
				t.Fatalf("selection=%+v outside=%q", sb, outside)
			}
			if sb == nil {
				return
			}
			if tc.wantError != "" {
				if sb.err == nil || !strings.Contains(sb.err.Error(), tc.wantError) {
					t.Fatalf("err=%v, want %s", sb.err, tc.wantError)
				}
				return
			}
			if sb.err != nil || sb.policy.Localhost || sb.allowsApproval() != tc.wantApproval {
				t.Fatalf("selection=%+v", sb)
			}
		})
	}
	t.Run("cancelled probe is not unavailability", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		stubSandboxProbe(t, "", ossandbox.ErrUnavailable)
		sb, outside := selectShellSandbox(ctx, settings.CodeSettings{}, shellOrigin{mode: permissions.ModeAuto}, false)
		if sb == nil || !errors.Is(sb.err, context.Canceled) || outside != "" {
			t.Fatalf("selection=%+v outside=%q", sb, outside)
		}
	})
}

func TestRequiredSandboxWorkspaceFollowsChild(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeTestFile(t, filepath.Join(ws, ".agents", "settings.json"), `{"sandbox":{"requireFullForWeb":true}}`)
	if LoadSettings(ws).SandboxFullRequired(true) {
		t.Fatal("untrusted settings applied")
	}
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
	t.Cleanup(func() { a.Close(t.Context()) })
	child := a.newChildAgent(a, childSpec{taskId: "c", workspace: t.TempDir(), mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeAcceptEdits, remote: true})
	a.engine.SetRemoteTurn(false)
	stubSandboxProbe(t, ossandbox.MethodSeccomp, nil)
	sb, outside := shellSandboxFor(t.Context(), child.cwd(), nil, turnShellOrigin(child.engine), false)
	if sb == nil || sb.err == nil || !strings.Contains(sb.err.Error(), "only partial") || outside != "" {
		t.Fatalf("child selection=%+v outside=%q", sb, outside)
	}
	if a.engine.SandboxRequired(false) || child.engine.SandboxRequired(false) {
		t.Fatal("web-only requirement applied to local origin")
	}
}

func TestRequiredSandboxWorktreeFloor(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
	t.Cleanup(func() { a.Close(t.Context()) })
	ws := t.TempDir()
	writeTestFile(t, filepath.Join(ws, ".agents", "settings.json"), `{"sandbox":{"required":true}}`)
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	a.switchWorktree(t.Context(), &activeWorktree{Root: ws, Dir: ws})
	a.switchWorktree(t.Context(), nil)
	if !a.engine.SandboxRequired(false) {
		t.Fatal("leaving the strict worktree dropped the acquired floor")
	}
}

func TestRequiredSandboxCheckerKeepsRestrictionsNotGrants(t *testing.T) {
	parent := permissions.NewEngine(permissions.ModeBypass, nil)
	checker := permissions.NewEngine(permissions.ModeReadOnly, nil)
	checker.CheckFor(parent, true)
	parent.TightenSandbox(false, true)
	if !checker.RemoteTurn() || !checker.SandboxRequired(true) || checker.SandboxRequired(false) || checker.SessionBypass() || checker.TurnMode() != permissions.ModeReadOnly {
		t.Fatal("checker lost remote restrictions or gained the parent's mode")
	}
	checker.CheckFor(parent, false)
	parent.SetRemoteTurn(true)
	if !checker.RemoteTurn() {
		t.Fatal("checker missed remote direction received during review")
	}
}

func TestRequiredSandboxOrgOnlyTightens(t *testing.T) {
	s := settings.CodeSettings{Sandbox: &settings.SandboxSettings{RequireFullForWeb: true}}
	o := orgSettings{keys: map[string]json.RawMessage{"sandbox": json.RawMessage(`{"required":true,"requireFullForWeb":false,"enabled":true,"allowLocalhost":true}`)}}
	o.apply(&s)
	if !s.Sandbox.Required || !s.Sandbox.RequireFullForWeb || s.SandboxAllowsApproval(false) || s.SandboxLocalhost() {
		t.Fatalf("org sandbox=%+v", s.Sandbox)
	}
}

func TestRequiredSandboxRefusesBeforeStartingWork(t *testing.T) {
	s, _ := newTestServer(t)
	writeUserCode(t, `{"sandbox":{"requireFullForWeb":true}}`)
	stubSandboxProbe(t, ossandbox.MethodSeccomp, nil)
	ws := t.TempDir()
	ls := newRemoteShellSession(t, s, ws)
	a := ls.agent
	if _, _, err := ls.runRemoteShell("pwd"); err == nil || !strings.Contains(err.Error(), "only partial") {
		t.Errorf("web !: %v", err)
	}
	a.engine.SetRemoteTurn(true)
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"Bash", map[string]any{"command": "pwd"}}, {"Bash", map[string]any{"command": "pwd", "run_in_background": true}}, {"Monitor", map[string]any{"command": "pwd", "description": "test"}},
	} {
		if got := callTool(t, a, tc.name, tc.args); !strings.Contains(got, "only partial") {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
	a.engine.SetMode(permissions.ModeReadOnly) // pwd needs no shell grant in this mode.
	skill := Skill{Name: "note", Source: SkillSourceUser, Body: "!`pwd`"}
	if got := skillPreloadPrompt(t.Context(), a.engine, ws, false, nil, skill, true, permissions.ModeAcceptEdits, nil); !strings.Contains(got, "only partial") {
		t.Errorf("remote preload: %q", got)
	}
	if got := skillPreloadPrompt(t.Context(), a.engine, ws, false, nil, skill, false, permissions.ModeAcceptEdits, nil); !strings.Contains(got, ws) {
		t.Errorf("local preload: %q", got)
	}
	if running := a.runningBackgroundWork(); len(running) != 0 {
		t.Fatalf("running work: %v", running)
	}
}

func TestRequiredSandboxChecksAgainAfterApproval(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	r := NewToolRegistry(ToolRegistryConfig{Workspace: ws, Engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil), ConfirmDangerous: func(context.Context, string, string, string) ConfirmResult {
		writeUserCode(t, `{"sandbox":{"required":true}}`)
		return ConfirmResult{Allowed: true}
	}})
	got := runRegistryBash(t, r, map[string]any{"command": "touch marker"})
	if !strings.Contains(got, "full sandbox protection is required") {
		t.Fatalf("result=%q", got)
	}
	if _, err := os.Stat(filepath.Join(ws, "marker")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker: %v", err)
	}
}

func TestRemoteDirectionDuringApproval(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	e := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	r := NewToolRegistry(ToolRegistryConfig{Workspace: ws, Engine: e, ConfirmDangerous: func(context.Context, string, string, string) ConfirmResult {
		e.SetRemoteTurn(true)
		return ConfirmResult{Allowed: true}
	}})
	if got := runRegistryBash(t, r, map[string]any{"command": "touch marker"}); !strings.Contains(got, "remote direction during approval") {
		t.Errorf("result=%q", got)
	}
	if _, err := os.Stat(filepath.Join(ws, "marker")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker: %v", err)
	}
}

func TestBackgroundResultCarriesOriginUntilClaimed(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir()})
	t.Cleanup(func() { a.Close(t.Context()) })
	a.engine.SetRemoteTurn(true)
	task := a.shellTasks.newTask("pwd", "workspace")
	a.engine.SetRemoteTurn(false)
	a.queueShellExit(task)
	if a.engine.RemoteTurn() {
		t.Fatal("undelivered result affected unrelated work")
	}
	if got := a.deliverPendingSubagentResults(); got != 1 || !a.engine.RemoteTurn() {
		t.Fatal("shell result lost its web origin")
	}
	a.engine.SetRemoteTurn(false)
	if got := a.deliverPendingSubagentResults(); got != 0 || a.engine.RemoteTurn() {
		t.Fatal("delivered result affected unrelated work")
	}
}

func TestDirectionCarriesOriginUntilClaimed(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir()})
	t.Cleanup(func() { a.Close(t.Context()) })
	if _, ok := a.steer(userNote{text: "never queued", remote: true}); ok || a.engine.RemoteTurn() {
		t.Fatal("idle direction changed authority")
	}
	_, done := a.beginTurn()
	_, ok := a.steer(userNote{text: "web", remote: true})
	done()
	if !ok || !a.engine.RemoteTurn() {
		t.Fatal("active turn kept local authority")
	}
	a.engine.SetRemoteTurn(false)
	a.queueUserNote(userNote{text: "local"})
	notes := a.takePendingNotes()
	if len(notes) != 2 || !a.engine.RemoteTurn() {
		t.Fatal("mixed notes lost web authority")
	}
	a.engine.SetRemoteTurn(false)
	if notes = a.takePendingNotes(); len(notes) != 0 || a.engine.RemoteTurn() {
		t.Fatal("claimed note affected an unrelated turn")
	}
}
