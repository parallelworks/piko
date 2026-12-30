package piko

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testlease"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

const heldSettings = `{"mouseClicks":false,"permissions":{"deny":["ReadFile(secret.txt)"]}}`

func settingsSession(t *testing.T, hold func(ws string)) (*clientTestRig, *liveSession) {
	t.Helper()
	return workflowRig(t, "native", func(workflowRequest) workflowReply { return workflowReply{Text: "done"} }, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
		testhome.WriteFile(t, filepath.Join(rig.ws, ".agents", "settings.json"), heldSettings)
		testhome.WriteFile(t, filepath.Join(rig.ws, ".agents", "commands", "deploy.md"), "Deploy.")
		testhome.WriteFile(t, filepath.Join(rig.ws, "secret.txt"), "the secret")
		hold(rig.ws)
	})
}

func TestNewSessionWaitsForHeldSettings(t *testing.T) {
	rig, ls := settingsSession(t, func(ws string) { testlease.HoldUntilAsked(t, filepath.Join(ws, ".agents", "settings.json")) })
	require.Contains(t, ls.agent.PermissionRules(), permissions.Rule{Raw: "ReadFile(secret.txt)", Source: permissions.SourceProject, Kind: permissions.KindDeny})
	require.NotContains(t, callTool(t, ls.agent, "ReadFile", map[string]any{"path": filepath.Join(rig.ws, "secret.txt")}), "the secret")
}

// The state is taken under a lock that the session's next update waits for.
func TestRunningSessionDoesNotWaitForHeldSettings(t *testing.T) {
	rig, ls := settingsSession(t, func(ws string) { require.NoError(t, settings.SaveWorkspaceSettingsTrust(ws, true)) })
	user, err := settings.ReadPath()
	require.NoError(t, err)
	for _, path := range []string{user, filepath.Join(rig.ws, ".agents", "settings.json"), filepath.Join(rig.ws, ".agents", "commands", "deploy.md")} {
		testlease.Hold(t, path)
	}
	for name, use := range map[string]func() string{
		"a state update":    func() string { return ls.emitState(nil).PermissionMode },
		"a display setting": func() string { return map[bool]string{false: "off", true: "on"}[ls.agent.MouseClicksEnabled()] },
		"a shell command": func() string {
			out, err := ls.agent.currentTools().Execute(t.Context(), bashCall("echo ran"))
			if err != nil {
				return err.Error()
			}
			return strings.TrimSpace(out.Text)
		},
		"opening it again": func() string {
			if _, err := newDaemonConn(rig.dial).attach(t.Context(), ls.id, "", false); err != nil {
				return err.Error()
			}
			return ls.agent.PermissionRules()[0].Raw
		},
	} {
		t.Run(name, func(t *testing.T) {
			answer := make(chan string, 1)
			go func() { answer <- use() }()
			want := map[string]string{"a state update": "bypass-permissions", "a display setting": "off", "a shell command": "ran", "opening it again": "ReadFile(secret.txt)"}[name]
			require.Contains(t, answered(t, answer), want)
		})
	}
}

func bashCall(command string) parallelworks.ToolCall {
	return parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "Bash", Arguments: `{"command":"` + command + `"}`}}
}

// Settings that were never read may ask for a sandbox, so the command doesn't run without them.
func TestStoppedShellCommandEndsItsWaitForSettings(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Model: "m"})
	path := filepath.Join(ws, ".agents", "settings.json")
	testhome.WriteFile(t, path, heldSettings)
	asked, _ := testlease.Hold(t, path)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ended := make(chan string, 1)
	go func() {
		_, _ = a.currentTools().Execute(ctx, bashCall("touch ran"))
		ended <- "ended"
	}()
	awaitOpen(t, asked)
	stop()
	answered(t, ended)
	require.NoFileExists(t, filepath.Join(ws, "ran"))
}

func TestOperationInWhatRunsWaitsOnlyForSettingsNeverRead(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	path := filepath.Join(ws, ".agents", "settings.json")
	testhome.WriteFile(t, path, heldSettings)
	testlease.HoldUntilAsked(t, path)
	require.Len(t, config.Recent(t.Context(), ws).PermissionRules(), 1)
}
