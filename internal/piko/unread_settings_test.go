package piko

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

// Opening a running session again rereads its rules, and a file that can't be read then has the ones it had.
func TestSessionKeepsItsRulesWhileASettingsFileCannotBeRead(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a file's mode keeps no one from reading it")
	}
	for _, name := range []string{"code.json", "settings.json", "settings.local.json"} {
		t.Run(name, func(t *testing.T) {
			var path string
			rig, ls := workflowRig(t, "native", func(workflowRequest) workflowReply { return workflowReply{Text: "done"} }, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
				var err error
				path, err = settings.ReadPath()
				require.NoError(t, err)
				if name != "code.json" {
					path = filepath.Join(rig.ws, ".agents", name)
				}
				testhome.WriteJSON(t, path, map[string]any{
					"permissions":   map[string]any{"deny": []string{"ReadFile(secret.txt)"}},
					"remoteControl": map[string]any{"maxPermissionMode": "read-only"},
				})
				testhome.WriteFile(t, filepath.Join(rig.ws, "secret.txt"), "the secret")
				require.NoError(t, settings.SaveWorkspaceSettingsTrust(rig.ws, true))
			})
			limit, trusted := remoteCeiling(), settings.LoadCode().WorkspaceTrusted(rig.ws)
			require.Equal(t, name == "code.json", limit == permissions.ModeReadOnly)
			require.Equal(t, name != "code.json", trusted)
			require.NoError(t, os.Chmod(path, 0))
			t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
			_, err := newDaemonConn(rig.dial).attach(t.Context(), ls.id, "", false)
			require.NoError(t, err)
			require.NotContains(t, callTool(t, ls.agent, "ReadFile", map[string]any{"path": "secret.txt"}), "the secret")
			require.Equal(t, limit, remoteCeiling())
			require.Equal(t, trusted, settings.LoadCode().WorkspaceTrusted(rig.ws))
		})
	}
}
