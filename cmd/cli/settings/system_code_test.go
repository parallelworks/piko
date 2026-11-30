package settings

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// useSystemCode points the machine-wide file at one holding body at perm, owned by the user the test runs as, who stands
// in for the machine's administrator, and returns its path.
func useSystemCode(t *testing.T, body string, perm os.FileMode) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the machine-wide settings file is Unix only")
	}
	path := filepath.Join(t.TempDir(), "code.json")
	if err := os.WriteFile(path, []byte(body), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(UseSystemCode(path, uint32(os.Getuid())))
	return path
}

func TestSystemSandboxRequirements(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		perm       os.FileMode
		want       SandboxRequirements
	}{
		{"administrator", `{"sandbox":{"requireFullForWeb":true,"enabled":true}}`, 0o644, SandboxRequirements{RequireFullForWeb: true}},
		{"workspace writable", `{"sandbox":{"required":true}}`, 0o666, SandboxRequirements{}},
		{"bad requirement", `{"sandbox":{"required":"no"}}`, 0o644, SandboxRequirements{Required: true}},
		{"bad file", `{`, 0o644, SandboxRequirements{Required: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useSystemCode(t, tc.body, tc.perm)
			if got := LoadSystemCode().Sandbox; got != tc.want {
				t.Errorf("sandbox=%+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSystemCodeReadsRemoteControlAndManaged(t *testing.T) {
	useSystemCode(t, `{"managed":true,"remoteControl":{"start":true,"selfConnect":false,"maxPermissionMode":"auto"}}`, 0o644)
	got := LoadSystemCode()
	if !got.Managed || got.RemoteControl == nil {
		t.Fatalf("got %+v, want a managed file with remote control", got)
	}
	if rc := got.RemoteControl; rc.Start == nil || !*rc.Start || rc.SelfConnect == nil || *rc.SelfConnect || rc.MaxPermissionMode != "auto" {
		t.Fatalf("remote control = %+v", rc)
	}
}

func TestSystemCodeAnotherUserCanWriteCountsAsAbsent(t *testing.T) {
	for _, perm := range []os.FileMode{0o664, 0o646} {
		useSystemCode(t, `{"managed":true,"remoteControl":{"start":true}}`, perm)
		if got := LoadSystemCode(); got.Managed || got.RemoteControl != nil {
			t.Fatalf("a %o file was read: %+v", perm, got)
		}
	}
}

func TestSystemCodeNotOwnedByTheAdministratorCountsAsAbsent(t *testing.T) {
	path := useSystemCode(t, `{"managed":true}`, 0o644)
	t.Cleanup(UseSystemCode(path, uint32(os.Getuid())+1))
	if got := LoadSystemCode(); got.Managed {
		t.Fatalf("a file another user owns was read: %+v", got)
	}
}

func TestSystemCodeManagedStaysManagedWhenItsRemoteControlDoesNotParse(t *testing.T) {
	useSystemCode(t, `{"managed":true,"remoteControl":{"start":"yes"}}`, 0o644)
	if got := LoadSystemCode(); !got.Managed || got.RemoteControl != nil {
		t.Fatalf("got %+v, want managed at the defaults", got)
	}
}

func TestSystemCodeMissingCountsAsAbsent(t *testing.T) {
	useSystemCode(t, `{"managed":true}`, 0o644)
	t.Cleanup(UseSystemCode(filepath.Join(t.TempDir(), "missing.json"), uint32(os.Getuid())))
	if got := LoadSystemCode(); got.Managed || got.RemoteControl != nil {
		t.Fatalf("a missing file was read: %+v", got)
	}
}

func TestSystemCodeADirectoryCountsAsManaged(t *testing.T) {
	useSystemCode(t, `{}`, 0o644)
	t.Cleanup(UseSystemCode(t.TempDir(), uint32(os.Getuid())))
	if got := LoadSystemCode(); !got.Managed {
		t.Fatalf("a directory at the path was read as absent: %+v", got)
	}
}

// A mistake in the administrator's file must close the machine: counting it as absent would hand remote control back
// to the user's file, which the agent's own commands can edit.
func TestSystemCodeTheAdministratorsFileThatDoesNotParseCountsAsManaged(t *testing.T) {
	for _, body := range []string{`{"managed":`, `[]`, `not json`} {
		useSystemCode(t, body, 0o644)
		if got := LoadSystemCode(); !got.Managed || got.RemoteControl != nil {
			t.Fatalf("%q: got %+v, want managed at the defaults", body, got)
		}
	}
}

func TestSystemCodeTheAdministratorsFileThatCannotBeReadCountsAsManaged(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	useSystemCode(t, `{"remoteControl":{"start":true}}`, 0o000)
	if got := LoadSystemCode(); !got.Managed || got.RemoteControl != nil {
		t.Fatalf("got %+v, want managed at the defaults", got)
	}
}

func TestSystemCodeUnmanagedWithBadRemoteControlStaysUnmanaged(t *testing.T) {
	useSystemCode(t, `{"remoteControl":{"start":"yes"}}`, 0o644)
	if got := LoadSystemCode(); got.Managed || got.RemoteControl != nil {
		t.Fatalf("got %+v, want an unmanaged file without remote control defaults", got)
	}
}
