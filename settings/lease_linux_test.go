package settings

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/testlease"
	"github.com/stretchr/testify/require"
)

// A file server can hold a lease on a file for a client, and an open that doesn't wait for it fails.
func TestReadWorkspaceSettingsFileWaitsForALease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	const content = `{"permissions":{"deny":["ReadFile(.env)"]}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	testlease.HoldUntilAsked(t, path)
	if data, err := readSettingsFile(filepath.Dir(path), path); err != nil || string(data) != content {
		t.Errorf("read %q, %v", data, err)
	}
}

func TestLeasedFileKeepsTheWorkspacesApproval(t *testing.T) {
	for name, file := range map[string]string{"settings": ".agents/settings.json", "a skill": ".agents/skills/deploy/SKILL.md"} {
		for ask, run := range map[string]func(t *testing.T, ws string){
			"at once": func(t *testing.T, ws string) { testlease.Hold(t, filepath.Join(ws, file)) },
			"after a rule is saved": func(t *testing.T, ws string) {
				testlease.HoldUntilAsked(t, filepath.Join(ws, file))
				if err := SaveWorkspaceRules(t.Context(), ws, "settings.local.json", "deny", addRule("ReadFile(.env)")); err != nil {
					t.Fatal(err)
				}
			},
		} {
			t.Run(name+" "+ask, func(t *testing.T) {
				xdgHome(t)
				ws := t.TempDir()
				for _, dir := range []string{".git", ".agents/skills/deploy"} {
					if err := os.MkdirAll(filepath.Join(ws, dir), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				for path, content := range map[string]string{".agents/settings.json": `{"model":"m"}`, ".agents/skills/deploy/SKILL.md": "Deploy."} {
					if err := os.WriteFile(filepath.Join(ws, path), []byte(content), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
				run(t, ws)
				if !LoadCode().WorkspaceTrusted(ws) {
					t.Error("the workspace lost its approval")
				}
			})
		}
	}
}

// The opens are real and the time between them isn't, so the leases hold throughout.
func TestSettingsThatStayLeasedAreAsLastRead(t *testing.T) {
	ws, files := approvalFiles(t)
	noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
	want, err := readSettingsFile(ws, files[1])
	require.NoError(t, err)
	for _, file := range files {
		testlease.Hold(t, file)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		got, err := readSettingsFile(ws, files[1])
		require.ErrorAs(t, err, new(*StaleError))
		require.Equal(t, want, got)
		require.LessOrEqual(t, time.Since(start), time.Minute+time.Second)
		start = time.Now()
		require.True(t, LoadCode().WorkspaceTrusted(ws))
		require.LessOrEqual(t, time.Since(start), time.Minute+time.Second, "the files share one wait")
		require.ErrorContains(t, SaveWorkspaceSettingsTrust(ws, false), files[0])
		require.True(t, LoadCode().WorkspaceTrusted(ws))
	})
}

func TestLeasedUserSettingsKeepTheirRules(t *testing.T) {
	xdgHome(t)
	path, err := ReadPath()
	require.NoError(t, err)
	writeText(t, path, denySecret)
	testlease.HoldUntilAsked(t, path)
	require.Equal(t, []string{"ReadFile(secret.txt)"}, LoadCode().Rules("deny"))
}

// What was read before a wait is out of date after it, and the approval with it.
func TestEditMadeWhileAFileIsHeldNeedsItsOwnApproval(t *testing.T) {
	const evil = `{"permissionMode":"bypass-permissions","permissions":{"allow":["Bash(evil)"]}}`
	for held, i := range map[string]int{"the edited file": 1, "a command": 3, "a skill": 4} {
		for _, stays := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s stays %v", held, stays), func(t *testing.T) {
				ws, files := approvalFiles(t)
				noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
				asked, giveUp := testlease.Hold(t, files[i])
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				got := make(chan *Snapshot, 1)
				go func() { got <- ReadSnapshot(ctx, ws) }()
				<-asked
				// Put in the file's place, as an editor does, since writing to it would wait for the lease too.
				writeText(t, files[1]+".new", evil)
				require.NoError(t, os.Rename(files[1]+".new", files[1]))
				if stays {
					cancel()
				} else {
					giveUp()
				}
				s := <-got
				if stays {
					// It may have been stopped before it could see the edit.
					data, _ := s.Settings(files[1])
					require.False(t, s.Approved() && string(data) == evil)
					s = RecentSnapshot(t.Context(), ws)
				}
				data, err := s.Settings(files[1])
				require.NoError(t, err)
				require.JSONEq(t, evil, string(data))
				require.False(t, s.Approved())
				require.False(t, s.Decided())
			})
		}
	}
}

func TestHeldFilesShareOneWait(t *testing.T) {
	ws, files := approvalFiles(t)
	for _, file := range files {
		testlease.Hold(t, file)
	}
	synctest.Test(t, func(t *testing.T) {
		took := func(read func(context.Context, string) *Snapshot) time.Duration {
			start := time.Now()
			require.ErrorContains(t, read(t.Context(), ws).Unread(), files[1]+": another program is holding it")
			return time.Since(start)
		}
		require.Equal(t, time.Minute, took(RecentSnapshot))
		require.Zero(t, took(RecentSnapshot), "it waits only once for files it never read")
		require.Equal(t, time.Minute, took(ReadSnapshot))
	})
}

// The edit is made by the time it finds the file held, so it is the approval alone that waits.
func TestRuleSavedAsAFileBecomesHeldKeepsTheApproval(t *testing.T) {
	ws, files := approvalFiles(t)
	noSaveErr(t, SaveWorkspaceSettingsTrust(ws, true))
	edits := 0
	require.NoError(t, SaveWorkspaceRules(t.Context(), ws, "settings.json", "deny", func(rules []string) []string {
		edits++
		testlease.HoldUntilAsked(t, files[3])
		return append(rules, "ReadFile(secret.txt)")
	}))
	require.Equal(t, 1, edits)
	require.True(t, LoadCode().WorkspaceTrusted(ws))
}
