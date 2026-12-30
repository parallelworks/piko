package piko

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

func TestSessionLosesWhatItWasAllowedOnceAnEditIsDeclined(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a file's mode keeps no one from reading it")
	}
	const approved = `{"permissions":{"allow":["Bash(make)"],"deny":["ReadFile(secret.txt)"]}}`
	settingsIn := func(ws string) string { return filepath.Join(ws, ".agents", "settings.json") }
	rig, ls := workflowRig(t, "native", func(workflowRequest) workflowReply { return workflowReply{Text: "done"} }, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
		testhome.WriteFile(t, settingsIn(rig.ws), approved)
		require.NoError(t, settings.SaveWorkspaceSettingsTrust(rig.ws, true))
	})
	kinds := func() (kinds []permissions.RuleKind) {
		_, err := newDaemonConn(rig.dial).attach(t.Context(), ls.id, "", false)
		require.NoError(t, err)
		for _, rule := range ls.agent.PermissionRules() {
			kinds = append(kinds, rule.Kind)
		}
		return kinds
	}
	require.Equal(t, []permissions.RuleKind{permissions.KindAllow, permissions.KindDeny}, kinds())
	// Another piko shows the edit and is told no. The daemon can't see it.
	const edited = `{"permissions":{"allow":["Bash(evil)"]}}`
	testhome.WriteFile(t, settingsIn(rig.ws), edited)
	elsewhere := t.TempDir()
	testhome.WriteFile(t, settingsIn(elsewhere), edited)
	require.NoError(t, settings.SaveWorkspaceSettingsTrust(elsewhere, false))
	folder := filepath.Dir(settingsIn(rig.ws))
	require.NoError(t, os.Chmod(folder, 0))
	t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	require.Equal(t, []permissions.RuleKind{permissions.KindDeny}, kinds())
}

// Opening a running session again rereads its rules, and a file that can't be read then has the ones it had.
func TestSessionKeepsItsRulesWhileASettingsFileCannotBeRead(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a file's mode keeps no one from reading it")
	}
	const standIn = "what stands in for code.json"
	for _, name := range []string{"code.json", standIn, "settings.json", "settings.local.json"} {
		t.Run(name, func(t *testing.T) {
			var path, unread string
			rig, ls := workflowRig(t, "native", func(workflowRequest) workflowReply { return workflowReply{Text: "done"} }, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
				var err error
				path, err = settings.ReadPath()
				require.NoError(t, err)
				unread = path
				switch name {
				case "code.json":
				case standIn:
					// Nothing saved code.json yet, and its folder can't be entered to see.
					require.NoFileExists(t, path)
					unread = filepath.Dir(path)
					require.NoError(t, os.MkdirAll(unread, 0o700))
					path, err = configdirs.UserSettings()
					require.NoError(t, err)
				default:
					path = filepath.Join(rig.ws, ".agents", name)
					unread = path
				}
				testhome.WriteJSON(t, path, map[string]any{
					"permissions":   map[string]any{"deny": []string{"ReadFile(secret.txt)"}},
					"remoteControl": map[string]any{"maxPermissionMode": "read-only"},
				})
				testhome.WriteFile(t, filepath.Join(rig.ws, "secret.txt"), "the secret")
				require.NoError(t, settings.SaveWorkspaceSettingsTrust(rig.ws, true))
			})
			limit, trusted := remoteCeiling(), settings.LoadCode().WorkspaceTrusted(rig.ws)
			users := name == "code.json" || name == standIn
			require.Equal(t, users, limit == permissions.ModeReadOnly)
			require.Equal(t, !users, trusted)
			require.NoError(t, os.Chmod(unread, 0))
			t.Cleanup(func() { _ = os.Chmod(unread, 0o700) })
			_, err := newDaemonConn(rig.dial).attach(t.Context(), ls.id, "", false)
			require.NoError(t, err)
			require.NotContains(t, callTool(t, ls.agent, "ReadFile", map[string]any{"path": "secret.txt"}), "the secret")
			require.Equal(t, limit, remoteCeiling())
			require.Equal(t, trusted, settings.LoadCode().WorkspaceTrusted(rig.ws))
		})
	}
}
