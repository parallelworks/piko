package settings

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"

	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/stretchr/testify/require"
)

// makeUnreadable has reads of path, a file or a folder, fail until the test ends or calls restore.
func makeUnreadable(t *testing.T, path string) (restore func()) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a file's mode keeps no one from reading it")
	}
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(path, 0))
	restore = func() { require.NoError(t, os.Chmod(path, info.Mode().Perm())) }
	t.Cleanup(func() { _ = os.Chmod(path, info.Mode().Perm()) })
	return restore
}

const denySecret = `{"permissions":{"deny":["ReadFile(secret.txt)"]}}`

// approvalFiles is a workspace with a file of each kind its approval covers.
func approvalFiles(t *testing.T) (ws string, files []string) {
	t.Helper()
	xdgHome(t)
	ws = t.TempDir()
	writeText(t, filepath.Join(ws, ".git", "HEAD"), "ref: refs/heads/main\n")
	for _, file := range [][2]string{
		{".mcp.json", `{"mcpServers":{}}`}, {".agents/settings.json", `{"model":"m"}`}, {".agents/settings.local.json", `{"effort":"low"}`},
		{".agents/commands/deploy.md", "Deploy."}, {".agents/skills/review/SKILL.md", "Review."},
	} {
		files = append(files, filepath.Join(ws, filepath.FromSlash(file[0])))
		writeText(t, files[len(files)-1], file[1])
	}
	return ws, files
}

// Another digest of the same files would ask every user again for the approvals they have given.
func TestWorkspaceSettingsDigestStaysTheSame(t *testing.T) {
	ws, _ := approvalFiles(t)
	noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
	require.Equal(t, map[string]bool{"7f6329a07d55f4614ad6c938b51bd5880b8d5e15c628c3fe2460d67359ece9a8": true}, LoadCode().WorkspaceSettingsTrust)
}

func TestUnreadFileKeepsTheWorkspacesApproval(t *testing.T) {
	_, files := approvalFiles(t)
	for i := range files {
		t.Run(filepath.Base(files[i]), func(t *testing.T) {
			ws, files := approvalFiles(t)
			noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
			restore := makeUnreadable(t, files[i])
			require.True(t, LoadCode().WorkspaceTrusted(ws))
			// An edit that can't be read yet is nothing the user approved, or declined.
			restore()
			writeText(t, files[i], "edited")
			makeUnreadable(t, files[i])
			require.False(t, LoadCode().WorkspaceTrusted(ws))
			require.False(t, LoadCode().WorkspaceTrustDecided(ws))
		})
	}
	t.Run("the folder they are in", func(t *testing.T) {
		ws, files := approvalFiles(t)
		noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
		makeUnreadable(t, filepath.Dir(files[1]))
		require.True(t, LoadCode().WorkspaceTrusted(ws))
	})
	t.Run("the only folder they are in", func(t *testing.T) {
		xdgHome(t)
		ws := t.TempDir()
		path := filepath.Join(ws, ".agents", "settings.json")
		writeText(t, path, denySecret)
		noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
		makeUnreadable(t, filepath.Dir(path))
		require.True(t, LoadCode().WorkspaceTrusted(ws))
	})
	t.Run("an edit read since", func(t *testing.T) {
		ws, files := approvalFiles(t)
		noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
		writeText(t, files[1], `{"permissions":{"allow":["Bash"]}}`)
		_, err := ReadWorkspaceSettingsFile(ws, files[1])
		require.NoError(t, err)
		makeUnreadable(t, filepath.Dir(files[1]))
		data, err := ReadWorkspaceSettingsFile(ws, files[1])
		require.ErrorAs(t, err, new(*StaleError))
		require.Contains(t, string(data), "Bash")
		require.False(t, LoadCode().WorkspaceTrusted(ws), "the approval was for what the file held before")
	})
	t.Run("another file edited meanwhile", func(t *testing.T) {
		ws, files := approvalFiles(t)
		noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
		makeUnreadable(t, files[0])
		writeText(t, files[1], `{"permissionMode":"bypass-permissions"}`)
		require.False(t, LoadCode().WorkspaceTrusted(ws))
	})
	t.Run("the user's own file", func(t *testing.T) {
		ws, _ := approvalFiles(t)
		noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
		path, err := ReadPath()
		require.NoError(t, err)
		require.True(t, LoadCode().WorkspaceTrusted(ws))
		makeUnreadable(t, path)
		require.True(t, LoadCode().WorkspaceTrusted(ws))
		_, err = LoadCodeStrict()
		require.ErrorIs(t, err, os.ErrPermission)
	})
}

// Nothing is known of settings that were never read, so there is nothing to keep.
func TestSettingsNeverReadAreNotApproved(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	path := filepath.Join(ws, ".agents", "settings.json")
	writeText(t, path, denySecret)
	restore := makeUnreadable(t, path)
	require.Equal(t, []string{path}, WorkspaceSettingsPaths(ws))
	require.False(t, LoadCode().WorkspaceTrusted(ws))
	require.False(t, LoadCode().WorkspaceTrustDecided(ws))
	restore()
	makeUnreadable(t, filepath.Dir(path))
	require.Empty(t, WorkspaceSettingsPaths(ws))
	require.False(t, LoadCode().WorkspaceTrusted(ws))
	require.True(t, LoadCode().WorkspaceTrustDecided(ws))
}

func TestNoAnswerIsSavedForAFileThatWasNotRead(t *testing.T) {
	for name, prepare := range map[string]func(ws string){
		"never read": func(string) {},
		"read before": func(ws string) {
			LoadCode().WorkspaceTrusted(ws)
		},
	} {
		for _, allow := range []bool{true, false} {
			t.Run(name, func(t *testing.T) {
				ws, files := approvalFiles(t)
				prepare(ws)
				restore := makeUnreadable(t, files[1])
				require.ErrorContains(t, SaveWorkspaceSettingsTrust(ws, allow), files[1])
				require.Empty(t, LoadCode().WorkspaceSettingsTrust)
				restore()
				require.False(t, LoadCode().WorkspaceTrustDecided(ws))
			})
		}
	}
	t.Run("where there was no file", func(t *testing.T) {
		ws, files := approvalFiles(t)
		for _, file := range files {
			require.NoError(t, os.Remove(file))
		}
		_, err := workspaceSettingsDigest(ws, files)
		require.NoError(t, err)
		writeText(t, files[1], denySecret)
		makeUnreadable(t, files[1])
		digest, err := workspaceSettingsDigest(ws, files)
		require.Error(t, err)
		require.Empty(t, digest)
	})
	t.Run("a read that breaks off", func(t *testing.T) {
		for _, r := range []io.Reader{strings.NewReader("half"), strings.NewReader("more than there was"), iotest.DataErrReader(io.MultiReader(strings.NewReader("half"), iotest.ErrReader(syscall.EIO)))} {
			require.Error(t, hashWhole(io.Discard, r, "settings.json", 8))
		}
		require.NoError(t, hashWhole(io.Discard, strings.NewReader("contents"), "settings.json", 8))
	})
	t.Run("more than is read of a file", func(t *testing.T) {
		ws, files := approvalFiles(t)
		require.NoError(t, os.Truncate(files[3], maxDigestReadBytes+1))
		require.ErrorContains(t, SaveWorkspaceSettingsTrust(ws, true), files[3])
		require.Empty(t, LoadCode().WorkspaceSettingsTrust)
	})
}

// Saving a rule edits a file the approval covers, and the new approval can't be worked out without the others.
func TestRuleIsNotSavedAtTheCostOfTheApproval(t *testing.T) {
	save := func(ws string) error {
		return SaveWorkspaceRules(t.Context(), ws, localSettingsFileName, "deny", addRule("ReadFile(secret.txt)"))
	}
	for name, unread := range map[string]func(t *testing.T, files []string) string{
		"a workspace file": func(_ *testing.T, files []string) string { return files[1] },
		"the user's file": func(t *testing.T, _ []string) string {
			path, err := ReadPath()
			require.NoError(t, err)
			return path
		},
	} {
		t.Run(name, func(t *testing.T) {
			ws, files := approvalFiles(t)
			noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
			before, err := os.ReadFile(files[2])
			require.NoError(t, err)
			path := unread(t, files)
			restore := makeUnreadable(t, path)
			require.ErrorContains(t, save(ws), path)
			restore()
			after, err := os.ReadFile(files[2])
			require.NoError(t, err)
			require.Equal(t, string(before), string(after))
			require.True(t, LoadCode().WorkspaceTrusted(ws))
			require.NoError(t, save(ws))
			require.True(t, LoadCode().WorkspaceTrusted(ws))
		})
	}
}

func TestUnreadWorkspaceSettingsReadAsLastRead(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	for _, name := range []string{"settings.json", localSettingsFileName} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(ws, ".agents", name)
			read := func() (string, error) {
				data, err := ReadWorkspaceSettingsFile(ws, path)
				return string(data), err
			}
			writeText(t, path, denySecret)
			restore := makeUnreadable(t, path)
			data, err := read()
			require.ErrorIs(t, err, os.ErrPermission, "it was never read")
			require.Empty(t, data)
			restore()
			_, err = read()
			require.NoError(t, err)
			// What piko writes there counts as read, or a rule added since would be gone.
			require.NoError(t, SaveWorkspaceRules(t.Context(), ws, name, "deny", addRule("ReadFile(added.txt)")))
			restore = makeUnreadable(t, path)
			data, err = read()
			require.ErrorAs(t, err, new(*StaleError))
			require.Contains(t, data, "secret.txt")
			require.Contains(t, data, "added.txt")
			restore()
			// A file that was removed has no content to go back to.
			require.NoError(t, os.Remove(path))
			_, err = read()
			require.ErrorIs(t, err, os.ErrNotExist)
			writeText(t, path, denySecret)
			makeUnreadable(t, path)
			data, err = read()
			require.ErrorIs(t, err, os.ErrPermission)
			require.Empty(t, data)
		})
	}
}

// code.json starts as a copy of the agents dir's settings, and once it is there nothing reads the rules in them again.
func TestSaveWaitsForTheSettingsItWouldCopy(t *testing.T) {
	xdgHome(t)
	seed, err := configdirs.UserSettings()
	require.NoError(t, err)
	writeText(t, seed, denySecret)
	restore := makeUnreadable(t, seed)
	require.ErrorContains(t, SaveCodeEffort("low"), seed)
	restore()
	require.NoError(t, SaveCodeEffort("low"))
	require.Equal(t, []string{"ReadFile(secret.txt)"}, LoadCode().Rules("deny"))
}
