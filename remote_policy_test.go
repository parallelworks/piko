package code

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/settings"
)

func TestLoadRemotePolicyDefaultsClosed(t *testing.T) {
	setTestHome(t)
	if got := loadRemotePolicy(); got.newSessionsOn || got.remoteStart || got.ceiling != permissions.DefaultRemoteCeiling {
		t.Fatalf("default policy = %+v, want closed at the default ceiling", got)
	}
	noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode("not-a-mode"))
	if got := loadRemotePolicy().ceiling; got != permissions.DefaultRemoteCeiling {
		t.Fatalf("an unparsable ceiling must fall back to the default, got %s", got)
	}
	noSaveErr(t, settings.SaveCodeRemoteNewSessions(true))
	noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode("bypass-permissions"))
	if got := loadRemotePolicy(); !got.newSessionsOn || got.ceiling != permissions.ModeBypass {
		t.Fatalf("saved policy = %+v, want always on at bypass", got)
	}
}

// A workspace settings file is repository-controlled: it can neither open the
// machine to remote drive nor raise the ceiling, even once trusted.
func TestWorkspaceSettingsCannotSetRemotePolicy(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	path := settings.ProjectSettingsPath(ws, "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"remoteControl":{"newSessions":true,"start":true,"maxPermissionMode":"bypass-permissions"},"permissionMode":"read-only"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	if got := LoadSettings(ws); got.PermissionMode != "read-only" {
		t.Fatalf("the trusted workspace file should apply: %+v", got)
	} else if got.RemoteControl != nil {
		t.Fatalf("workspace remote policy leaked into the merge: %+v", got)
	}
	if got := loadRemotePolicy(); got.newSessionsOn || got.remoteStart || got.ceiling != permissions.DefaultRemoteCeiling {
		t.Fatalf("policy = %+v, want the user default untouched by the workspace file", got)
	}
}
