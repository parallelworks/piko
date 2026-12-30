package claudecode

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountProfilesIsolateCredentialsWithoutChangingTheProcess(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "existing"))
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "existing-subscription-token")
	t.Setenv("ANTHROPIC_API_KEY", "explicit-api-key")
	for _, name := range []string{"work", "personal", "giraffesyo@pw", "giraffesyo@pw.example", "personal.backup"} {
		cfg, err := CreateAccountConfig(t.Context(), name)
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
	cfg, err := AccountConfig("default")
	if err != nil || cfg.Env != nil {
		t.Fatal("default did not preserve the existing login")
	}
	names, err := Accounts()
	if err != nil || !slices.Equal(names, []string{"default", "giraffesyo@pw", "giraffesyo@pw.example", "personal", "personal.backup", "work"}) {
		t.Fatalf("accounts=%v %v", names, err)
	}
	for _, name := range []string{"../work", "/tmp/work", "a/b", `a\b`, "a/../work", "a b", ".", "..", "work.lock", "a\x00b", "a\nb", strings.Repeat("a", 65)} {
		if _, err := CreateAccountConfig(t.Context(), name); err == nil {
			t.Fatalf("accepted account name %q", name)
		}
	}
	if _, err := AccountConfig("missing"); err == nil {
		t.Fatal("missing profile silently fell back")
	}
}

func TestAccountsExcludesLockDirectories(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	root := filepath.Join(home, ".config", "pw", "claude-code", "accounts")
	for _, name := range []string{"work", "work.lock", "orphan.lock", "personal.backup"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, name), 0700))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "work.lock", ".claude.json"), nil, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "file"), nil, 0600))
	_, err := CreateAccountConfig(t.Context(), "new.lock")
	require.ErrorIs(t, err, ErrInvalidAccountName)
	require.NoDirExists(t, filepath.Join(root, "new.lock"))
	_, err = AccountConfig("work.lock")
	require.ErrorIs(t, err, ErrInvalidAccountName)

	names, err := Accounts()
	require.NoError(t, err)
	require.Equal(t, []string{"default", "personal.backup", "work"}, names)
}

func TestSameProfileFollowsTheFilesystem(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	for _, name := range []string{"work", "personal"} {
		_, err := CreateAccountConfig(t.Context(), name)
		require.NoError(t, err)
	}
	work, err := accountDirectory("work")
	require.NoError(t, err)
	upper := filepath.Join(filepath.Dir(work), "WORK")
	_, err = os.Stat(upper)
	ignoresCase := err == nil

	require.True(t, SameProfile("work", "work"))
	require.True(t, SameProfile("", "default"))
	require.Equal(t, ignoresCase, SameProfile("work", "WORK"))
	for _, other := range []string{"personal", "missing", "default", "", "../accounts/work"} {
		require.False(t, SameProfile("work", other), other)
		require.False(t, SameProfile(other, "work"), other)
	}
	if !ignoresCase {
		require.NoError(t, os.Mkdir(upper, 0700))
		require.False(t, SameProfile("work", "WORK"), "two profiles that differ in case")
	}
	if os.Symlink(work, filepath.Join(filepath.Dir(work), "link")) == nil {
		require.False(t, SameProfile("work", "link"), "a link is no profile")
	}
}

func TestExplicitTranscriptResumeKeepsItsSourceAcrossProfiles(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Policy: allowClaude, Env: []string{"CLAUDE_CONFIG_DIR=" + dir}, SessionID: "native-session"}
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

func TestTranscriptIsFoundWhateverItsAccountsPath(t *testing.T) {
	names := []string{"plain", "a[1]"}
	if runtime.GOOS != "windows" {
		names = append(names, `a\b`)
	}
	for _, name := range names {
		dir := filepath.Join(t.TempDir(), name)
		want := filepath.Join(dir, "projects", "workspace", "conversation.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(want), 0o700))
		require.NoError(t, os.WriteFile(want, nil, 0o600))
		found, err := FindTranscript(Config{Env: []string{"CLAUDE_CONFIG_DIR=" + dir}}, "conversation")
		require.NoError(t, err, name)
		require.Equal(t, want, found)
	}
}

func TestTranscriptIsFoundNextToAFolderThatCantBeEntered(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder this user can't enter")
	}
	for _, mode := range []fs.FileMode{0, 0o600} {
		dir := t.TempDir()
		locked := filepath.Join(dir, "projects", "locked")
		require.NoError(t, os.MkdirAll(locked, 0o700))
		require.NoError(t, os.Chmod(locked, mode))
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		cfg := Config{Env: []string{"CLAUDE_CONFIG_DIR=" + dir}}
		found, err := FindTranscript(cfg, "conversation")
		require.ErrorContains(t, err, "cannot locate Claude conversation", "no folder has it, found %q", found)

		want := filepath.Join(dir, "projects", "workspace", "conversation.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(want), 0o700))
		require.NoError(t, os.WriteFile(want, nil, 0o600))
		found, err = FindTranscript(cfg, "conversation")
		require.NoError(t, err, mode)
		require.Equal(t, want, found)
	}
}

func TestMissingTranscriptNeverStartsANewConversation(t *testing.T) {
	cfg := Config{Policy: allowClaude, Binary: "must-not-execute", Resume: true, TranscriptPath: filepath.Join(t.TempDir(), "missing.jsonl")}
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
	status, err := SubscriptionStatus(t.Context(), Config{Policy: allowClaude})
	if err != nil || !status.LoggedIn || status.Email != "a@example.com" {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	login, err := LoginCommand(t.Context(), "work", allowClaude)
	if err != nil || login.Path != filepath.Join(bin, "claude") {
		t.Fatalf("login=%v err=%v", login, err)
	}
	onPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(onPath, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", onPath+string(os.PathListSeparator)+"/usr/bin:/bin")
	login, err = LoginCommand(t.Context(), "work", allowClaude)
	if err != nil || login.Path != filepath.Join(onPath, "claude") {
		t.Fatalf("the copy on PATH did not take precedence: login=%v err=%v", login, err)
	}
}

func TestRemoveAccountSignsOutBeforeDeletingTheProfile(t *testing.T) {
	free := func() error { return nil }
	inUse := errors.New("a session started on the account")
	for _, scenario := range []string{"signs-out", "stays-signed-in", "goes-into-use"} {
		t.Run(scenario, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
			t.Setenv("PW_CLAUDE_REMOVAL_HELPER", "1")
			t.Setenv("PW_CLAUDE_REMOVAL_SCENARIO", scenario)
			binary := fakeClaudeBinary(t, "^TestAccountRemovalSubprocess$")
			t.Setenv("PATH", filepath.Dir(binary)+string(os.PathListSeparator)+os.Getenv("PATH"))
			cfg, err := CreateAccountConfig(t.Context(), "work")
			require.NoError(t, err)
			dir := strings.TrimPrefix(cfg.Env[len(cfg.Env)-1], "CLAUDE_CONFIG_DIR=")

			switch scenario {
			case "signs-out":
				require.NoError(t, RemoveAccount(t.Context(), "work", allowClaude, free))
				require.NoDirExists(t, dir)
				names, err := Accounts()
				require.NoError(t, err)
				require.Equal(t, []string{"default"}, names)
			case "stays-signed-in":
				err := RemoveAccount(t.Context(), "work", allowClaude, free)
				require.ErrorContains(t, err, "still signed in")
				require.ErrorIs(t, err, ErrSignOutFailed)
				require.DirExists(t, dir)
			case "goes-into-use":
				require.ErrorIs(t, RemoveAccount(t.Context(), "work", allowClaude, func() error { return inUse }), inUse)
				require.DirExists(t, dir)
			}
		})
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	require.ErrorIs(t, RemoveAccount(t.Context(), "default", allowClaude, free), ErrDefaultAccount)
	require.ErrorIs(t, RemoveAccount(t.Context(), "../work", allowClaude, free), ErrInvalidAccountName)
	require.ErrorIs(t, RemoveAccount(t.Context(), "missing", allowClaude, free), fs.ErrNotExist)
}

func TestAccountRemovalSubprocess(t *testing.T) {
	if os.Getenv("PW_CLAUDE_REMOVAL_HELPER") != "1" {
		return
	}
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	marker := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "signed-out")
	switch strings.Join(args[1:], " ") {
	case "auth logout":
		if os.Getenv("PW_CLAUDE_REMOVAL_SCENARIO") != "stays-signed-in" {
			_ = os.WriteFile(marker, nil, 0o600)
		}
		os.Exit(0)
	case "auth status":
		if _, err := os.Stat(marker); err == nil {
			fmt.Println(`{"loggedIn":false,"authMethod":"none"}`)
			os.Exit(1)
		}
		fmt.Println(`{"loggedIn":true,"authMethod":"claude.ai"}`)
		os.Exit(0)
	}
	os.Exit(3)
}
