package claudecode

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/stretchr/testify/require"
)

func TestRenameAccountPreservesProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	before, err := CreateAccountConfig(t.Context(), "work")
	require.NoError(t, err)
	dir, err := configDirectory(before)
	require.NoError(t, err)
	transcript := filepath.Join(dir, "projects", "workspace", "conversation.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(transcript), 0700))
	require.NoError(t, os.WriteFile(transcript, []byte("test conversation"), 0600))
	require.NoError(t, RenameAccount(t.Context(), "work", "Work-Subscription"))
	require.Equal(t, "Work-Subscription", AccountLabel("work"))
	after, err := AccountConfig("work")
	require.NoError(t, err)
	require.Equal(t, before, after)
	found, err := FindTranscript(after, "conversation")
	require.NoError(t, err)
	require.Equal(t, transcript, found)
	_, err = CreateAccountConfig(t.Context(), "work-subscription")
	require.ErrorIs(t, err, ErrAccountNameTaken)
	require.NoError(t, RenameAccount(t.Context(), "work", "work"))
	require.Empty(t, AccountLabel("work"))
	_, err = CreateAccountConfig(t.Context(), "work-subscription")
	require.NoError(t, err)
}

func TestRenameAccountRejectsInvalidAndDuplicateNames(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	for _, name := range []string{"work", "personal", "Default"} {
		_, err := CreateAccountConfig(t.Context(), name)
		require.NoError(t, err)
	}
	for _, name := range []string{"", "..", "../work", "bad name", "profile.lock", strings.Repeat("a", 65)} {
		require.ErrorIs(t, RenameAccount(t.Context(), "work", name), ErrInvalidAccountName)
	}
	require.ErrorIs(t, RenameAccount(t.Context(), "missing", "another"), fs.ErrNotExist)
	require.ErrorIs(t, RenameAccount(t.Context(), "default", "another"), ErrDefaultAccount)
	require.ErrorIs(t, RenameAccount(t.Context(), "work", "Default"), ErrDefaultAccount)
	require.NoError(t, RenameAccount(t.Context(), "Default", "Legacy"))
	require.Equal(t, "Legacy", AccountLabel("Default"))
	require.NoError(t, RenameAccount(t.Context(), "Default", "Default"))
	require.Empty(t, AccountLabel("Default"))
	require.ErrorIs(t, RenameAccount(t.Context(), "work", "Personal"), ErrAccountNameTaken)
	require.NoError(t, RenameAccount(t.Context(), "personal", "Private"))
	require.ErrorIs(t, RenameAccount(t.Context(), "work", "private"), ErrAccountNameTaken)
	require.Empty(t, AccountLabel("work"))
}

func TestLegacyAccountCreationDoesNotShowDuplicateDisplayNames(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	_, err := CreateAccountConfig(t.Context(), "work")
	require.NoError(t, err)
	require.NoError(t, RenameAccount(t.Context(), "work", "Office"))
	names, err := Accounts()
	require.NoError(t, err)
	require.Equal(t, "Office", AccountDisplayNames(names)["work"])

	dir, err := accountDirectory("office")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0700))
	names, err = Accounts()
	require.NoError(t, err)
	require.Contains(t, names, "office")
	require.Empty(t, AccountDisplayNames(names)["work"])
}

func TestAccountDisplayNamesDoesNotShowTheSameLabelTwice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	for _, name := range []string{"work", "personal"} {
		_, err := CreateAccountConfig(t.Context(), name)
		require.NoError(t, err)
		dir, err := accountDirectory(name)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".piko-account-label"), []byte("Office"), 0600))
	}
	names, err := Accounts()
	require.NoError(t, err)
	require.Equal(t, map[string]string{"personal": "Office"}, AccountDisplayNames(names))
}

func TestResettingAccountLabelRestoresItsExactProfileName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	for _, name := range []string{"work", "Work"} {
		_, err := CreateAccountConfig(t.Context(), name)
		require.NoError(t, err)
	}
	require.NoError(t, RenameAccount(t.Context(), "work", "Office"))
	require.NoError(t, RenameAccount(t.Context(), "work", "work"))
	require.Empty(t, AccountLabel("work"))
}

func TestRemoveAccountAcquiresProfileLockBeforeSigningOut(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("PW_CLAUDE_REMOVAL_HELPER", "1")
	binary := fakeClaudeBinary(t, "^TestAccountRemovalSubprocess$")
	t.Setenv("PATH", filepath.Dir(binary)+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg, err := CreateAccountConfig(t.Context(), "work")
	require.NoError(t, err)
	dir, err := configDirectory(cfg)
	require.NoError(t, err)
	lockDir, err := appdirs.ConfigFile("claude-code", "profile-locks")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(lockDir, nil, 0600))
	require.Error(t, RemoveAccount(t.Context(), "work", allowClaude, func() error { return nil }))
	require.NoFileExists(t, filepath.Join(dir, "signed-out"))
	require.DirExists(t, dir)
}

func TestConcurrentAccountRenamesCannotTakeTheSameLabel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	names := []string{"work", "personal"}
	for _, name := range names {
		_, err := CreateAccountConfig(t.Context(), name)
		require.NoError(t, err)
	}
	var renames sync.WaitGroup
	results := make([]error, len(names))
	for i, name := range names {
		renames.Go(func() { results[i] = RenameAccount(t.Context(), name, "Shared") })
	}
	renames.Wait()
	require.ElementsMatch(t, []error{nil, ErrAccountNameTaken}, results)
}
