package settings

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// useSystemCode points SystemCodePath at a file holding body at perm, owned by the user the test runs as, who stands
// in for the machine's administrator.
func useSystemCode(t *testing.T, body string, perm os.FileMode) {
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
	prevPath, prevOwner := SystemCodePath, SystemCodeOwner
	SystemCodePath, SystemCodeOwner = path, uint32(os.Getuid())
	t.Cleanup(func() { SystemCodePath, SystemCodeOwner = prevPath, prevOwner })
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
	useSystemCode(t, `{"managed":true}`, 0o644)
	SystemCodeOwner++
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
	SystemCodePath = filepath.Join(t.TempDir(), "missing.json")
	if got := LoadSystemCode(); got.Managed || got.RemoteControl != nil {
		t.Fatalf("a missing file was read: %+v", got)
	}
}

func TestSystemCodeADirectoryCountsAsManaged(t *testing.T) {
	useSystemCode(t, `{}`, 0o644)
	SystemCodePath = t.TempDir()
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
