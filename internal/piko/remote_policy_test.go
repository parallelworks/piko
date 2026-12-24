package piko

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
)

// useSystemCode writes body as the machine-wide settings file, where setTestHome pointed it, owned by the user the
// test runs as, who stands in for the machine's administrator.
func useSystemCode(t *testing.T, body string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the machine-wide settings file is Unix only")
	}
	writeSystemCode(t, body, 0o644)
}

const managedMachine = `{"managed":true,"remoteControl":{"newSessions":true,"start":true,"selfConnect":false,"maxPermissionMode":"auto"}}`

// A command the agent runs can edit the user's file, so a managed machine reads its policy from the system file alone.
func TestManagedMachineTakesItsRemotePolicyFromItsOwnFile(t *testing.T) {
	setTestHome(t)
	noSaveErr(t, settings.SaveCodeRemoteControl(func(rc *settings.RemoteControlSettings) {
		rc.NewSessions, rc.Start, rc.MaxPermissionMode = new(false), new(false), "bypass-permissions"
	}))
	useSystemCode(t, managedMachine)
	got := loadRemotePolicy()
	if !got.managed || !got.newSessionsOn || !got.remoteStart || got.selfConnect || got.ceiling != permissions.ModeAuto {
		t.Fatalf("policy = %+v, want the machine's file alone", got)
	}
	if !got.wire().Managed {
		t.Fatal("clients learn the policy is managed, to stop offering changes to it")
	}
}

func TestMachineFileSetsDefaultsTheUsersFileOverrides(t *testing.T) {
	setTestHome(t)
	useSystemCode(t, `{"remoteControl":{"start":true,"maxPermissionMode":"auto"}}`)
	noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode("read-only"))
	got := loadRemotePolicy()
	if got.managed || !got.remoteStart || got.ceiling != permissions.ModeReadOnly {
		t.Fatalf("policy = %+v, want the machine's start under the user's ceiling", got)
	}
}

func TestManagedMachineRefusesRemotePolicyChanges(t *testing.T) {
	_, srv := newTestServer(t)
	useSystemCode(t, managedMachine)
	status, body := do(t, http.MethodPatch, srv.URL+"/v1/remote-policy", strings.NewReader(`{"maxPermissionMode":"bypass-permissions"}`))
	if status != http.StatusForbidden || !strings.Contains(string(body), "machine_managed") {
		t.Fatalf("PATCH = %d %s, want machine_managed", status, body)
	}
	if rc := settings.LoadCode().RemoteControl; rc != nil {
		t.Fatalf("the user's file changed: %+v", rc)
	}
	agent := &Agent{}
	agent.SetRemoteStart(false)
	agent.SetRemoteShell(true)
	if got := agent.CycleRemoteCeiling(); got != permissions.ModeAuto.String() {
		t.Fatalf("the ceiling cycled to %s on a managed machine", got)
	}
	if rc := settings.LoadCode().RemoteControl; rc != nil {
		t.Fatalf("the in-process setters changed the user's file: %+v", rc)
	}
}

// Anything that reaches the socket on a managed machine runs as the daemon's user, as the agent's own commands do, so
// none of it is the owner.
func TestManagedMachineHoldsEveryRequestToTheRemoteGate(t *testing.T) {
	setTestHome(t)
	var user string
	handler := managedRemote(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		user = r.Header.Get(serverapi.UserHeader)
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/status", nil))
	if user != "" {
		t.Fatalf("an unmanaged machine's own request was marked remote as %q", user)
	}
	useSystemCode(t, managedMachine)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/status", nil))
	if user == "" {
		t.Fatal("a managed machine's request without X-PW-User was served as the owner's")
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/status", nil)
	req.Header.Set(serverapi.UserHeader, "ana")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if user != "ana" {
		t.Fatalf("the bridge's user became %q", user)
	}
}

func TestLoadRemotePolicyDefaultsClosed(t *testing.T) {
	setTestHome(t)
	if got := loadRemotePolicy(); got.newSessionsOn || got.remoteStart || got.remoteShell || got.ceiling != permissions.DefaultRemoteCeiling {
		t.Fatalf("default policy = %+v, want closed at the default ceiling", got)
	}
	noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode("not-a-mode"))
	if got := loadRemotePolicy().ceiling; got != permissions.DefaultRemoteCeiling {
		t.Fatalf("an unparsable ceiling must fall back to the default, got %s", got)
	}
	noSaveErr(t, settings.SaveCodeRemoteNewSessions(true))
	noSaveErr(t, settings.SaveCodeRemoteShell(true))
	noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode("bypass-permissions"))
	if got := loadRemotePolicy(); !got.newSessionsOn || !got.remoteShell || got.ceiling != permissions.ModeBypass {
		t.Fatalf("saved policy = %+v, want always on with shell at bypass", got)
	}
}

func writeSystemCode(t *testing.T, body string, perm os.FileMode) {
	t.Helper()
	path := settings.SystemCodePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), perm); err != nil {
		t.Fatal(err)
	}
	// WriteFile leaves an existing file's mode, and the umask trims a new one's.
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

// The machine's administrator sets what the owner's own file leaves unset, and
// the owner's file still has the last word.
func TestRemotePolicyTakesTheMachineDefaultsUnderTheOwners(t *testing.T) {
	setTestHome(t)
	writeSystemCode(t, `{"remoteControl":{"newSessions":true,"start":true,"maxPermissionMode":"auto","selfConnect":false}}`, 0o644)
	got := loadRemotePolicy()
	if !got.newSessionsOn || !got.remoteStart || got.ceiling != permissions.ModeAuto || got.selfConnect {
		t.Fatalf("policy = %+v, want the machine defaults", got)
	}
	noSaveErr(t, settings.SaveCodeRemoteStart(false))
	got = loadRemotePolicy()
	if got.remoteStart {
		t.Fatalf("the owner turned remote start off, policy = %+v", got)
	}
	if !got.newSessionsOn || got.ceiling != permissions.ModeAuto || got.selfConnect {
		t.Fatalf("the owner's file set only remote start, policy = %+v", got)
	}
}

func TestRemotePolicyIgnoresMachineDefaultsOthersCanWrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not keep Unix permission bits")
	}
	setTestHome(t)
	writeSystemCode(t, `{"remoteControl":{"start":true}}`, 0o666)
	if got := loadRemotePolicy(); got.remoteStart {
		t.Fatalf("a world-writable machine file opened remote start: %+v", got)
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
	if err := os.WriteFile(path, []byte(`{"remoteControl":{"newSessions":true,"start":true,"shell":true,"maxPermissionMode":"bypass-permissions"},"permissionMode":"read-only"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	if got := config.Load(ws); got.PermissionMode != "read-only" {
		t.Fatalf("the trusted workspace file should apply: %+v", got)
	} else if got.RemoteControl != nil {
		t.Fatalf("workspace remote policy leaked into the merge: %+v", got)
	}
	if got := loadRemotePolicy(); got.newSessionsOn || got.remoteStart || got.remoteShell || got.ceiling != permissions.DefaultRemoteCeiling {
		t.Fatalf("policy = %+v, want the user default untouched by the workspace file", got)
	}
}
