// Package testhome gives a test a home folder of its own, and the files and git repositories it works on. Only tests import it.
package testhome

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/settings"
)

// Set gives the test a new home folder, which it returns: git's global config, piko's settings, its cache and its state
// all go there, and no organization settings apply. It sets the XDG variables too, since they win over HOME: on a
// machine that exports them, a test would otherwise read and write the user's own files.
func Set(t testing.TB) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir reads USERPROFILE on Windows
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	// A test run inside a workspace would otherwise read the image's machine defaults. The user the test runs as stands
	// in for the machine's administrator, who owns the file.
	t.Cleanup(settings.UseSystemCode(filepath.Join(home, "etc", "pw", "code.json"), uint32(os.Getuid())))
	config.Organization.ResetForTest()
	t.Cleanup(config.Organization.ResetForTest)
	return home
}

// WriteFile writes content to path, making the folders it is in.
func WriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// WriteJSON writes v to path as JSON, making the folders it is in.
func WriteJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	WriteFile(t, path, string(data))
}

// AppendFile adds text to the end of path, which it creates if it is missing.
func AppendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}
