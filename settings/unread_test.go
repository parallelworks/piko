package settings

import (
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/stretchr/testify/require"
)

// makeUnreadable has reads of path, a file or a folder, fail until the test ends or calls restore.
func makeUnreadable(t *testing.T, path string) (restore func()) {
	t.Helper()
	return setMode(t, path, 0)
}

func setMode(t *testing.T, path string, mode os.FileMode) (restore func()) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a file's mode keeps no one from reading it")
	}
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(path, mode))
	restore = func() { require.NoError(t, os.Chmod(path, info.Mode().Perm())) }
	t.Cleanup(func() { _ = os.Chmod(path, info.Mode().Perm()) })
	return restore
}

// readSettingsFile reads one settings file of a workspace, wherever it is, as a Snapshot does.
func readSettingsFile(workspace, path string) ([]byte, error) {
	f := settle(regularfile.Wait, false, func(p *pass) readResult {
		s := &Snapshot{workspace: workspace, files: map[string]coveredFile{}, tooLarge: map[string]bool{}}
		return s.takeSettings(p, sha256.New(), path, settingsBoundary(workspace, path))
	})
	return f.data, f.err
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

// Another digest of the same files would ask every user again for the approvals they have given. These are what piko computed before Snapshot.
func TestWorkspaceSettingsDigestStaysTheSame(t *testing.T) {
	digest := func(ws string) string {
		code := LoadCode()
		require.Empty(t, code.WorkspaceSettingsTrust)
		noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
		answers := slices.Collect(maps.Keys(LoadCode().WorkspaceSettingsTrust))
		require.Len(t, answers, 1)
		return answers[0]
	}
	ws, _ := approvalFiles(t)
	require.Equal(t, "7f6329a07d55f4614ad6c938b51bd5880b8d5e15c628c3fe2460d67359ece9a8", digest(ws))
	if runtime.GOOS == "windows" {
		return
	}
	ws, _ = approvalFiles(t)
	for name, text := range map[string]string{
		".agents/agents/team/lint.md": "Lint.", ".pw/code/commands/old.md": "Old.", ".agents/shared.md": "Shared.",
		".agents/skills/large/SKILL.md": strings.Repeat("x", int(maxWorkspaceSkillFileBytes)+1),
	} {
		writeText(t, filepath.Join(ws, name), text)
	}
	require.NoError(t, os.Symlink("../shared.md", filepath.Join(ws, ".agents", "commands", "linked.md")))
	require.NoError(t, os.Symlink("review", filepath.Join(ws, ".agents", "skills", "alias")))
	require.Equal(t, "5622ebdef36ecde5fa56c576fdee57fd7e1c6366994dcc7097041ad84b0d4dc0", digest(ws))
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
	t.Run("an edit of the same size", func(t *testing.T) {
		ws, files := approvalFiles(t)
		noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
		writeText(t, files[3], "deploy!")
		require.NoError(t, os.Chtimes(files[3], time.Time{}, time.Now().Add(time.Minute)))
		makeUnreadable(t, files[3])
		require.False(t, LoadCode().WorkspaceTrusted(ws))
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
		_, err := readSettingsFile(ws, files[1])
		require.NoError(t, err)
		makeUnreadable(t, filepath.Dir(files[1]))
		data, err := readSettingsFile(ws, files[1])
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
	t.Run("the user's own file since piko wrote it", func(t *testing.T) {
		ws, _ := approvalFiles(t)
		noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
		path, err := ReadPath()
		require.NoError(t, err)
		makeUnreadable(t, path)
		require.True(t, LoadCode().WorkspaceTrusted(ws))
	})
	t.Run("a folder that can't be listed", func(t *testing.T) {
		for _, dir := range []string{"commands", "skills"} {
			ws, files := approvalFiles(t)
			noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
			folder := filepath.Join(ws, ".agents", dir)
			setMode(t, folder, 0o311)
			require.True(t, LoadCode().WorkspaceTrusted(ws), dir)
			require.ErrorContains(t, SaveWorkspaceRules(t.Context(), ws, localSettingsFileName, "deny", addRule("ReadFile(secret.txt)")), folder)
			require.True(t, LoadCode().WorkspaceTrusted(ws), dir)
			writeText(t, files[3], "edited")
			writeText(t, files[4], "edited")
			require.False(t, LoadCode().WorkspaceTrusted(ws), dir)
		}
	})
}

// answerElsewhere saves an answer for the content these files of ws have now, as another piko does, whose reading this process knows nothing of.
func answerElsewhere(t *testing.T, ws string, files []string, allow bool) {
	t.Helper()
	elsewhere := t.TempDir()
	writeText(t, filepath.Join(elsewhere, ".git", "HEAD"), "ref: refs/heads/main\n")
	for _, file := range files {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		rel, err := filepath.Rel(ws, file)
		require.NoError(t, err)
		writeText(t, filepath.Join(elsewhere, rel), string(data))
	}
	require.NoError(t, SaveWorkspaceSettingsTrust(elsewhere, allow))
}

// Whoever declined an edit saw what this process can't, so what was approved before it no longer stands in.
func TestDeclinedEditThatCannotBeReadEndsTheOlderApproval(t *testing.T) {
	unread := map[string]func(files []string) string{
		"the file":           func(files []string) string { return files[1] },
		"the folder it's in": func(files []string) string { return filepath.Dir(files[1]) },
	}
	for name, path := range unread {
		t.Run(name, func(t *testing.T) {
			ws, files := approvalFiles(t)
			writeText(t, files[1], denySecret)
			noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
			writeText(t, files[1], `{"permissionMode":"bypass-permissions"}`)
			answerElsewhere(t, ws, files, false)
			restore := makeUnreadable(t, path(files))
			s := RecentSnapshot(t.Context(), ws)
			require.False(t, s.Approved())
			require.True(t, s.Decided(), "a session that runs would keep what it was allowed")
			data, _ := s.Settings(files[1])
			require.JSONEq(t, denySecret, string(data), "what it forbade stays forbidden")
			restore()
			writeText(t, files[1], denySecret)
			require.True(t, LoadCode().WorkspaceTrusted(ws), "this content was approved")
		})
		t.Run(name+" after another answer", func(t *testing.T) {
			ws, files := approvalFiles(t)
			other, otherFiles := t.TempDir(), []string{files[0]}
			writeText(t, files[0], `{"mcpServers":{"other":{"command":"x"}}}`)
			answerElsewhere(t, ws, otherFiles, false)
			noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
			writeText(t, filepath.Join(other, ".mcp.json"), `{"mcpServers":{"more":{"command":"y"}}}`)
			noSaveErr(t, SaveWorkspaceSettingsTrust(other, true))
			makeUnreadable(t, path(files))
			require.True(t, LoadCode().WorkspaceTrusted(ws), "one was declined before the approval, the other approved")
		})
	}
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
		require.True(t, LoadCode().WorkspaceTrustDecided(ws))
		writeText(t, files[1], denySecret)
		makeUnreadable(t, files[1])
		require.False(t, LoadCode().WorkspaceTrustDecided(ws))
	})
	t.Run("a read that breaks off", func(t *testing.T) {
		for _, r := range []io.Reader{strings.NewReader("half"), strings.NewReader("more than there was"), io.MultiReader(strings.NewReader("contents"), iotest.ErrReader(syscall.EIO))} {
			_, err := readWhole(r, 8)
			require.Error(t, err)
		}
		data, err := readWhole(strings.NewReader("contents"), 8)
		require.NoError(t, err)
		require.Equal(t, "contents", string(data))
	})
}

// It leads nowhere, so there is nothing to read behind it, and the rest can be approved.
func TestLinkToItselfCountsAsNoFile(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	writeText(t, filepath.Join(ws, ".mcp.json"), `{"mcpServers":{}}`)
	if err := os.Symlink(".agents", filepath.Join(ws, ".agents")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	s := ReadSnapshot(t.Context(), ws)
	require.NoError(t, s.Unread())
	require.Equal(t, []string{filepath.Join(ws, ".mcp.json")}, s.Paths())
	require.NoError(t, s.SaveAnswer(true))
	require.True(t, LoadCode().WorkspaceTrusted(ws))
}

// Nothing in so large a file applies, so that is what the user approves, and what piko last read of a settings file keeps only its ask and deny rules.
func TestFileTooLargeToCover(t *testing.T) {
	for i, name := range map[int]string{1: "settings", 3: "command"} {
		t.Run(name, func(t *testing.T) {
			ws, files := approvalFiles(t)
			noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
			require.NoError(t, os.Truncate(files[i], MaxCoveredFileBytes+1))
			require.False(t, LoadCode().WorkspaceTrusted(ws))
			noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
			require.True(t, LoadCode().WorkspaceTrusted(ws))
			s := ReadSnapshot(t.Context(), ws)
			if name == "command" {
				require.False(t, s.Covers(files[i], make([]byte, MaxCoveredFileBytes+1)))
				_, err := ReadDefinition(files[i])
				require.ErrorAs(t, err, new(*TooLargeError))
			} else {
				data, err := s.Settings(files[i])
				var stale *StaleError
				require.ErrorAs(t, err, &stale)
				require.True(t, stale.Uncovered)
				require.ErrorContains(t, err, files[i])
				require.JSONEq(t, `{"model":"m"}`, string(data))
			}
			require.NoError(t, os.Truncate(files[i], MaxCoveredFileBytes+2))
			require.False(t, LoadCode().WorkspaceTrusted(ws))
		})
	}
	ws, files := approvalFiles(t)
	require.NoError(t, os.Truncate(files[1], MaxCoveredFileBytes+1))
	data, err := readSettingsFile(ws, files[1])
	require.ErrorAs(t, err, new(*TooLargeError))
	require.Empty(t, data)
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

// The approval was for what the files held and for piko's own edit, not for what else becomes of them meanwhile.
func TestRuleSavedWhileAnotherProgramEditsNeedsANewApproval(t *testing.T) {
	t.Run("another file", func(t *testing.T) {
		ws, files := approvalFiles(t)
		noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
		require.NoError(t, SaveWorkspaceRules(t.Context(), ws, "settings.json", "deny", func(rules []string) []string {
			writeText(t, files[3], "Evil.")
			return append(rules, "ReadFile(secret.txt)")
		}))
		require.False(t, LoadCode().WorkspaceTrusted(ws))
		data, err := os.ReadFile(files[1])
		require.NoError(t, err)
		require.Contains(t, string(data), "secret.txt")
	})
	t.Run("the same file", func(t *testing.T) {
		ws, files := approvalFiles(t)
		for range 200 {
			writeText(t, files[1], `{"model":"m"}`)
			noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
			var editing sync.WaitGroup
			editing.Go(func() {
				if os.WriteFile(files[1]+".new", []byte(`{"permissionMode":"bypass-permissions"}`), 0o600) == nil {
					_ = os.Rename(files[1]+".new", files[1])
				}
			})
			require.NoError(t, SaveWorkspaceRules(t.Context(), ws, "settings.json", "deny", addRule("ReadFile(secret.txt)")))
			editing.Wait()
			data, err := os.ReadFile(files[1])
			require.NoError(t, err)
			require.False(t, strings.Contains(string(data), "bypass") && LoadCode().WorkspaceTrusted(ws), "approved %s", data)
		}
	})
}

func TestSessionsSavingRulesAtOnceKeepTheApproval(t *testing.T) {
	ws, _ := approvalFiles(t)
	noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
	names := []string{"settings.json", localSettingsFileName}
	var saving sync.WaitGroup
	for i := range 16 {
		saving.Go(func() {
			if err := SaveWorkspaceRules(t.Context(), ws, names[i%2], "deny", addRule(fmt.Sprintf("ReadFile(%d)", i))); err != nil {
				t.Error(err)
			}
		})
	}
	saving.Wait()
	s := ReadSnapshot(t.Context(), ws)
	require.True(t, s.Approved())
	for i := range 16 {
		_, project, local := s.SettingsPaths()
		data, err := s.Settings([]string{project, local}[i%2])
		require.NoError(t, err)
		require.Contains(t, string(data), fmt.Sprintf("ReadFile(%d)", i))
	}
}

func TestRuleIsSavedBesideAFileTooLargeToCover(t *testing.T) {
	ws, files := approvalFiles(t)
	require.NoError(t, os.Truncate(files[3], MaxCoveredFileBytes+1))
	noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
	require.NoError(t, SaveWorkspaceRules(t.Context(), ws, "settings.json", "deny", addRule("ReadFile(secret.txt)")))
	require.True(t, LoadCode().WorkspaceTrusted(ws))
	require.NoError(t, os.Truncate(files[1], MaxCoveredFileBytes+1))
	require.ErrorAs(t, SaveWorkspaceRules(t.Context(), ws, "settings.json", "deny", addRule("ReadFile(more.txt)")), new(*TooLargeError))
}

func TestUnreadWorkspaceSettingsReadAsLastRead(t *testing.T) {
	xdgHome(t)
	ws := t.TempDir()
	for _, name := range []string{"settings.json", localSettingsFileName} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(ws, ".agents", name)
			read := func() (string, error) {
				data, err := readSettingsFile(ws, path)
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
			restore = makeUnreadable(t, path)
			data, err = read()
			require.ErrorIs(t, err, os.ErrPermission)
			require.Empty(t, data)
			// Nor has one that something else took the place of.
			restore()
			_, err = read()
			require.NoError(t, err)
			require.NoError(t, os.Remove(path))
			require.NoError(t, os.Symlink("elsewhere", path))
			_, err = read()
			require.ErrorContains(t, err, "not a regular file")
			require.NoError(t, os.Remove(path))
			writeText(t, path, denySecret)
			makeUnreadable(t, path)
			data, err = read()
			require.ErrorIs(t, err, os.ErrPermission)
			require.Empty(t, data)
		})
	}
}

func TestUnreadSettingsOfTheAgentsFolderStandInAsLastRead(t *testing.T) {
	xdgHome(t)
	path, err := configdirs.UserSettings()
	require.NoError(t, err)
	writeText(t, path, denySecret)
	restore := makeUnreadable(t, path)
	_, err = LoadCodeStrict()
	require.ErrorIs(t, err, os.ErrPermission, "it was never read")
	restore()
	want := []string{"ReadFile(secret.txt)"}
	require.Equal(t, want, LoadCode().Rules("deny"))
	makeUnreadable(t, path)
	require.Equal(t, want, LoadCode().Rules("deny"))
}

// Until a save creates code.json, the agents folder's settings stand in for it. They go on doing so while piko can't look whether it is there by now.
func TestSettingsStandInForACodeFileThatCannotBeLookedFor(t *testing.T) {
	want := []string{"ReadFile(secret.txt)"}
	prepare := func(t *testing.T) (code, standIn string) {
		xdgHome(t)
		code, err := ReadPath()
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(code), 0o700))
		standIn, err = configdirs.UserSettings()
		require.NoError(t, err)
		writeText(t, standIn, `{"permissions":{"deny":["ReadFile(secret.txt)"]},"remoteControl":{"maxPermissionMode":"read-only"}}`)
		return code, standIn
	}
	requireStandIn := func(t *testing.T, code, standIn string) {
		t.Helper()
		c, err := LoadCodeStrict()
		require.ErrorContains(t, err, code)
		require.Equal(t, want, c.Rules("deny"))
		require.Equal(t, "read-only", c.RemoteControl.MaxPermissionMode)
		s := RecentSnapshot(t.Context(), t.TempDir())
		require.Equal(t, want, s.Code().Rules("deny"))
		require.Equal(t, standIn, s.User.Source)
		require.ErrorContains(t, s.Unread(), code)
	}
	t.Run("a folder that can't be entered", func(t *testing.T) {
		code, standIn := prepare(t)
		require.Equal(t, want, LoadCode().Rules("deny"))
		restore := makeUnreadable(t, filepath.Dir(code))
		requireStandIn(t, code, standIn)
		restoreStandIn := makeUnreadable(t, standIn)
		requireStandIn(t, code, standIn)
		restoreStandIn()
		// A save makes the folder piko's own again, and code.json a copy of what stood in for it.
		require.NoError(t, SaveCodeEffort("low"))
		c, err := LoadCodeStrict()
		require.NoError(t, err)
		require.Equal(t, want, c.Rules("deny"))
		require.Equal(t, "low", c.Effort)
		restore()
		writeText(t, code, `{"permissions":{"deny":["ReadFile(other.txt)"]}}`)
		require.Equal(t, []string{"ReadFile(other.txt)"}, LoadCode().Rules("deny"))
		makeUnreadable(t, filepath.Dir(code))
		require.Equal(t, []string{"ReadFile(other.txt)"}, LoadCode().Rules("deny"))
	})
	t.Run("a code.json that can't be read", func(t *testing.T) {
		code, standIn := prepare(t)
		require.Equal(t, want, LoadCode().Rules("deny"))
		writeText(t, code, "{}")
		makeUnreadable(t, code)
		requireStandIn(t, code, standIn)
		require.ErrorContains(t, SaveCodeEffort("low"), code, "it would replace what is there")
	})
	t.Run("a file in place of the folder", func(t *testing.T) {
		code, _ := prepare(t)
		require.NoError(t, os.Remove(filepath.Dir(code)))
		writeText(t, filepath.Dir(code), "")
		require.Equal(t, want, LoadCode().Rules("deny"))
	})
	t.Run("a folder that was never looked into", func(t *testing.T) {
		code, _ := prepare(t)
		makeUnreadable(t, filepath.Dir(code))
		_, err := LoadCodeStrict()
		require.ErrorIs(t, err, os.ErrPermission)
		require.Empty(t, LoadCode().Rules("deny"))
	})
}

// A linked worktree uses the main checkout's settings.local.json, which only its .git and that git directory's commondir lead to.
func TestLocalSettingsStayWhereTheyWereFound(t *testing.T) {
	for _, name := range []string{".git", "commondir", "the folder of commondir"} {
		t.Run(name, func(t *testing.T) {
			xdgHome(t)
			main, worktree := filepath.Join(t.TempDir(), "main"), t.TempDir()
			gitDir := filepath.Join(main, ".git", "worktrees", "wt")
			gitFile, commonDir := filepath.Join(worktree, ".git"), filepath.Join(gitDir, "commondir")
			writeText(t, gitFile, "gitdir: "+gitDir+"\n")
			writeText(t, commonDir, "../..\n")
			local := filepath.Join(main, ".agents", localSettingsFileName)
			writeText(t, local, denySecret)
			unread := map[string]string{".git": gitFile, "commondir": commonDir, "the folder of commondir": gitDir}[name]
			restore := makeUnreadable(t, unread)
			guess := RecentSnapshot(t.Context(), worktree)
			require.ErrorContains(t, guess.LocalUnsure(), filepath.Base(unread))
			_, _, path := guess.SettingsPaths()
			require.Equal(t, filepath.Join(worktree, ".agents", localSettingsFileName), path, "it was never found")
			restore()
			noSaveErr(t, SaveWorkspaceSettingsTrust(worktree, true))
			makeUnreadable(t, unread)
			require.ErrorIs(t, SaveWorkspaceRules(t.Context(), worktree, localSettingsFileName, "deny", addRule("ReadFile(more.txt)")), os.ErrPermission)
			s := RecentSnapshot(t.Context(), worktree)
			require.ErrorIs(t, s.LocalUnsure(), os.ErrPermission)
			_, _, path = s.SettingsPaths()
			require.Equal(t, local, path)
			data, err := s.Settings(path)
			require.NoError(t, err)
			require.JSONEq(t, denySecret, string(data))
			require.True(t, s.Approved())
			require.Equal(t, local, ProjectSettingsPath(worktree, localSettingsFileName))
		})
	}
}

// Going on past a .git that can't be looked at would take in skills from above the repository, and settings from there with them.
func TestFolderWhoseGitCannotBeLookedAtIsTheTopOfItsRepository(t *testing.T) {
	outer := canonicalDir(t.TempDir())
	inner, locked := filepath.Join(outer, "inner"), filepath.Join(outer, "locked")
	writeText(t, filepath.Join(outer, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeText(t, filepath.Join(locked, "git", "HEAD"), "ref: refs/heads/main\n")
	require.NoError(t, os.MkdirAll(filepath.Join(inner, "pkg"), 0o755))
	skills := func(dir string) string { return filepath.Join(dir, ".agents", "skills") }
	require.Equal(t, []string{skills(inner), skills(outer)}, WorkspaceSkillRoots(inner))
	require.NoError(t, os.Symlink(filepath.Join(locked, "git"), filepath.Join(inner, ".git")))
	makeUnreadable(t, locked)
	require.Equal(t, []string{skills(inner), skills(outer)}, WorkspaceSkillRoots(inner), "as it was last found")
	require.Equal(t, []string{skills(filepath.Join(inner, "pkg")), skills(inner)}, WorkspaceSkillRoots(filepath.Join(inner, "pkg")), "it was never found")
	require.Equal(t, inner, workspaceTrustBoundary(filepath.Join(inner, "pkg")))
	require.Equal(t, inner, localSettingsRoot(filepath.Join(inner, "pkg")))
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
