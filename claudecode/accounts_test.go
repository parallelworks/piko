package claudecode

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestAccountProfilesIsolateCredentialsWithoutChangingTheProcess(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "existing"))
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "existing-subscription-token")
	t.Setenv("ANTHROPIC_API_KEY", "explicit-api-key")
	for _, name := range []string{"work", "personal", "giraffesyo@pw", "giraffesyo@pw.example", "personal.backup"} {
		cfg, err := AccountConfig(name, true)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]string{}
		for _, v := range cfg.Env {
			k, v, _ := strings.Cut(v, "=")
			values[k] = v
		}
		if filepath.Base(values["CLAUDE_CONFIG_DIR"]) != name || values["CLAUDE_CODE_OAUTH_TOKEN"] != "" || values["ANTHROPIC_API_KEY"] != "explicit-api-key" {
			t.Fatalf("unexpected profile environment for %s", name)
		}
	}
	if os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") != "existing-subscription-token" {
		t.Fatal("profile selection modified the daemon environment")
	}
	cfg, err := AccountConfig("default", false)
	if err != nil || cfg.Env != nil {
		t.Fatal("default did not preserve the existing login")
	}
	names, err := Accounts()
	if err != nil || !slices.Equal(names, []string{"default", "giraffesyo@pw", "giraffesyo@pw.example", "personal", "personal.backup", "work"}) {
		t.Fatalf("accounts=%v %v", names, err)
	}
	for _, name := range []string{"../work", "/tmp/work", "a/b", `a\b`, "a/../work", "a b", ".", "..", "a\x00b", "a\nb", strings.Repeat("a", 65)} {
		if _, err := AccountConfig(name, true); err == nil {
			t.Fatalf("accepted account name %q", name)
		}
	}
	if _, err := AccountConfig("missing", false); err == nil {
		t.Fatal("missing profile silently fell back")
	}
}

func TestExplicitTranscriptResumeKeepsItsSourceAcrossProfiles(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Env: []string{"CLAUDE_CONFIG_DIR=" + dir}, SessionID: "native-session"}
	original := filepath.Join(dir, "projects", "workspace", "native-session.jsonl")
	if err := os.MkdirAll(filepath.Dir(original), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, []byte("conversation"), 0600); err != nil {
		t.Fatal(err)
	}
	if path := TranscriptPath(cfg, original); path != original {
		t.Fatalf("path=%q", path)
	}
	if path, err := FindTranscript(cfg, cfg.SessionID); err != nil || path != original {
		t.Fatalf("found=%s %v", path, err)
	}
	if path := TranscriptPath(cfg, filepath.Join(t.TempDir(), "native-session.jsonl")); path != "" {
		t.Fatal("accepted an unrelated transcript path")
	}
	cfg.Resume = true
	cfg.TranscriptPath = original
	if path := TranscriptPath(cfg, filepath.Join(t.TempDir(), "native-session.jsonl")); path != original {
		t.Fatal("profile switch lost the source transcript")
	}
	if _, err := FindTranscript(cfg, "*"); err == nil {
		t.Fatal("accepted a glob as a session identity")
	}
}

func TestMissingTranscriptNeverStartsANewConversation(t *testing.T) {
	cfg := Config{Binary: "must-not-execute", Resume: true, TranscriptPath: filepath.Join(t.TempDir(), "missing.jsonl")}
	if err := runCLI(t.Context(), cfg, "continue", func(Event) error { return nil }); err == nil || !strings.Contains(err.Error(), "transcript is unavailable") {
		t.Fatalf("missing history did not fail before launch: %v", err)
	}
}

func TestOfficialInstallIsFoundWithoutClaudeOnPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture is a shell script")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("PATH", "/usr/bin:/bin")
	if Installed() {
		t.Fatal("found Claude before it was installed")
	}
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' '{\"loggedIn\":true,\"authMethod\":\"claude.ai\",\"email\":\"a@example.com\"}'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if !Installed() {
		t.Fatal("did not find the official install")
	}
	status, err := SubscriptionStatus(t.Context(), Config{})
	if err != nil || !status.LoggedIn || status.Email != "a@example.com" {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	login, err := LoginCommand(t.Context(), "work")
	if err != nil || login.Path != filepath.Join(bin, "claude") {
		t.Fatalf("login=%v err=%v", login, err)
	}
	onPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(onPath, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", onPath+string(os.PathListSeparator)+"/usr/bin:/bin")
	login, err = LoginCommand(t.Context(), "work")
	if err != nil || login.Path != filepath.Join(onPath, "claude") {
		t.Fatalf("the copy on PATH did not take precedence: login=%v err=%v", login, err)
	}
}
