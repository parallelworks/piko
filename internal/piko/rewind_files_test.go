package piko

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

func previewRewind(t *testing.T, rig *clientTestRig, ls *liveSession, id string) serverapi.RewindFiles {
	t.Helper()
	status, body := remoteRequest(t, rig, http.MethodGet, "/v1/sessions/"+ls.currentId()+"/checkpoints/"+id+"/files", nil)
	require.Equal(t, http.StatusOK, status, string(body))
	var files serverapi.RewindFiles
	require.NoError(t, json.Unmarshal(body, &files))
	require.NotEmpty(t, files.Revision)
	return files
}

func acceptRewind(t *testing.T, rig *clientTestRig, ls *liveSession, request serverapi.RewindRequest) (int, serverapi.RewindResponse, string) {
	t.Helper()
	status, body := remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.currentId()+"/rewind", request)
	var result serverapi.RewindResponse
	if status == http.StatusOK {
		require.NoError(t, json.Unmarshal(body, &result))
	}
	return status, result, string(body)
}

func changedPaths(files serverapi.RewindFiles) map[string]serverapi.DiffStatus {
	changes := map[string]serverapi.DiffStatus{}
	for _, file := range files.Changes.Files {
		changes[file.Path] = file.Status
	}
	return changes
}

func treeOf(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		tree[path] = string(data)
		return err
	}))
	return tree
}

func TestAcceptedRewindRestoresWhatThePreviewListedAndLeavesTheRest(t *testing.T) {
	for _, mode := range []serverapi.RewindMode{serverapi.RewindCode, serverapi.RewindCodeAndConversation} {
		t.Run(string(mode), func(t *testing.T) {
			rig := newClientTestRigWithModel(t, "http://localhost:0")
			ls := rewindSession(t, rig)
			a := ls.agent
			edited, created := filepath.Join(a.cwd(), "sub", "edited.txt"), filepath.Join(a.cwd(), "created.txt")
			deleted, reverted := filepath.Join(a.cwd(), "deleted.txt"), filepath.Join(a.cwd(), "reverted.txt")
			outside := filepath.Join(t.TempDir(), "outside.txt")
			for _, path := range []string{edited, deleted, reverted, outside} {
				testhome.WriteFile(t, path, "before")
			}
			id := checkpointEdits(t, a, edited, created, deleted, reverted, outside)
			require.NoError(t, os.Remove(deleted))
			testhome.WriteFile(t, reverted, "before")

			dir, err := a.checkpoints.dirPath()
			require.NoError(t, err)
			workspace, store := treeOf(t, a.cwd()), treeOf(t, dir)
			files := previewRewind(t, rig, ls, id)
			require.Equal(t, workspace, treeOf(t, a.cwd()), "a preview changes no file")
			require.Equal(t, store, treeOf(t, dir), "a preview saves nothing")
			require.Equal(t, map[string]serverapi.DiffStatus{
				"sub/edited.txt": serverapi.DiffModified, "created.txt": serverapi.DiffDeleted, "deleted.txt": serverapi.DiffAdded,
			}, changedPaths(files), "a file already as it was isn't listed")
			require.Equal(t, []serverapi.RewindSkippedFile{{Path: outside, Reason: serverapi.RewindSkipOutsideWorkspace}}, files.Skipped)
			for _, file := range files.Changes.Files {
				if file.Path == "sub/edited.txt" {
					require.Equal(t, []string{"-after", "+before"}, file.Hunks[0].Lines, "the lines read from the file as it is to the file as it will be")
				}
			}

			status, _, body := acceptRewind(t, rig, ls, serverapi.RewindRequest{CheckpointId: id, Mode: mode})
			require.Equal(t, http.StatusForbidden, status, "a rewind that accepts no preview still restores every file or none")
			require.Contains(t, body, "rewind_read_only")
			require.Equal(t, workspace, treeOf(t, a.cwd()))

			status, result, body := acceptRewind(t, rig, ls, serverapi.RewindRequest{CheckpointId: id, Mode: mode, Revision: files.Revision})
			require.Equal(t, http.StatusOK, status, body)
			require.Equal(t, 3, result.FilesRestored)
			require.Equal(t, 1, result.FilesSkipped)
			requireRewindContent(t, edited, "before")
			requireRewindContent(t, deleted, "before")
			require.NoFileExists(t, created)
			requireRewindContent(t, outside, "after")

			if mode == serverapi.RewindCode {
				again := previewRewind(t, rig, ls, id)
				require.Empty(t, again.Changes.Files)
				require.Equal(t, files.Skipped, again.Skipped)
				local, err := a.Rewind(t.Context(), id, serverapi.RewindCode)
				require.NoError(t, err)
				require.Equal(t, 1, local.FilesRestored, "the computer can still restore the file the web left")
				requireRewindContent(t, outside, "before")
				return
			}
			testhome.WriteFile(t, reverted, "changed since the rewind")
			undone := previewRewind(t, rig, ls, result.UndoID)
			require.Len(t, undone.Changes.Files, 4, "a file the rewind had no need to change can need undoing later")
			require.Empty(t, undone.Skipped)
			require.Equal(t, serverapi.RewindCodeAndConversation, result.UndoMode)
			status, _, body = acceptRewind(t, rig, ls, serverapi.RewindRequest{CheckpointId: result.UndoID, Mode: result.UndoMode})
			require.Equal(t, http.StatusOK, status, body)
			require.Equal(t, workspace, treeOf(t, a.cwd()))
			require.Len(t, a.ConversationHistory(), 1)
		})
	}
}

func TestAcceptedRewindOfUnchangedFilesCanBeUndone(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls := rewindSession(t, rig)
	path := filepath.Join(ls.agent.cwd(), "edit.txt")
	testhome.WriteFile(t, path, "before")
	id := checkpointEdits(t, ls.agent, path)
	testhome.WriteFile(t, path, "before")
	files := previewRewind(t, rig, ls, id)
	require.Empty(t, files.Changes.Files)
	status, result, body := acceptRewind(t, rig, ls, serverapi.RewindRequest{CheckpointId: id, Mode: serverapi.RewindCodeAndConversation, Revision: files.Revision})
	require.Equal(t, http.StatusOK, status, body)
	require.Zero(t, result.FilesRestored)
	testhome.WriteFile(t, path, "changed since the rewind")
	status, _, body = acceptRewind(t, rig, ls, serverapi.RewindRequest{CheckpointId: result.UndoID, Mode: result.UndoMode})
	require.Equal(t, http.StatusOK, status, body)
	requireRewindContent(t, path, "before")
	require.Len(t, ls.agent.ConversationHistory(), 1)
}

func TestRewindUndoModeFollowsWhetherFilesWereInvolved(t *testing.T) {
	a := newRewindTestAgent(t)
	path := filepath.Join(a.cwd(), "edit.txt")
	id := checkpointEdits(t, a, path)
	for mode, undo := range map[serverapi.RewindMode]serverapi.RewindMode{
		serverapi.RewindConversation:        serverapi.RewindConversation,
		serverapi.RewindCodeAndConversation: serverapi.RewindCodeAndConversation,
	} {
		rewound, err := a.Rewind(t.Context(), id, mode)
		require.NoError(t, err)
		require.Equal(t, undo, rewound.UndoMode)
		_, err = a.Rewind(t.Context(), rewound.UndoID, rewound.UndoMode)
		require.NoError(t, err)
	}
}

func TestRewindPreviewShowsNoContentsARemoteReaderIsRefused(t *testing.T) {
	const secret = "the-secret-contents"
	key := "-----BEGIN PRIVATE KEY-----\n" + secret + "\n-----END PRIVATE KEY-----\n"
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	for name, tc := range map[string]struct {
		file, before string
		rules        []permissions.Rule
	}{
		"dotenv":                 {file: ".env", before: secret},
		"key file":               {file: "server.key", before: secret},
		"key in an ordinary one": {file: "notes.txt", before: key},
		"reads denied":           {file: "notes.txt", before: secret, rules: []permissions.Rule{denyRule("ReadFile")}},
		"reads asked about":      {file: "notes.txt", before: secret, rules: []permissions.Rule{askRule("ReadFile")}},
	} {
		t.Run(name, func(t *testing.T) {
			ls := rewindSession(t, rig)
			path := filepath.Join(ls.agent.cwd(), tc.file)
			testhome.WriteFile(t, path, tc.before)
			id := checkpointEdits(t, ls.agent, path)
			ls.agent.engine.SetRules(tc.rules)
			status, body := remoteRequest(t, rig, http.MethodGet, "/v1/sessions/"+ls.currentId()+"/checkpoints/"+id+"/files", nil)
			require.Equal(t, http.StatusOK, status, string(body))
			require.NotContains(t, string(body), secret)
			files := previewRewind(t, rig, ls, id)
			require.Equal(t, map[string]serverapi.DiffStatus{tc.file: serverapi.DiffModified}, changedPaths(files), "it is still named")
			status, _, answer := acceptRewind(t, rig, ls, serverapi.RewindRequest{CheckpointId: id, Mode: serverapi.RewindCode, Revision: files.Revision})
			require.Equal(t, http.StatusOK, status, answer)
			requireRewindContent(t, path, tc.before)
		})
	}
}

func TestAcceptedRewindRefusesFilesChangedSinceThePreview(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls := rewindSession(t, rig)
	a := ls.agent
	first, second := filepath.Join(a.cwd(), "first.txt"), filepath.Join(a.cwd(), "second.txt")
	testhome.WriteFile(t, first, "before")
	testhome.WriteFile(t, second, "before")
	id := checkpointEdits(t, a, first, second)
	for name, change := range map[string]func(){
		"edited":       func() { testhome.WriteFile(t, second, "my own edit") },
		"removed":      func() { require.NoError(t, os.Remove(second)) },
		"now denied":   func() { a.engine.SetRules([]permissions.Rule{denyRule("WriteFile(second.txt)")}) },
		"mode changed": func() { require.NoError(t, os.Chmod(second, 0o600)) },
	} {
		t.Run(name, func(t *testing.T) {
			a.engine.SetRules(nil)
			require.NoError(t, os.RemoveAll(second))
			testhome.WriteFile(t, second, "after")
			require.NoError(t, os.Chmod(second, 0o644))
			files := previewRewind(t, rig, ls, id)
			require.Len(t, files.Changes.Files, 2)
			change()
			now, history, points := treeOf(t, a.cwd()), a.ConversationHistory(), a.RewindCheckpoints()
			status, _, body := acceptRewind(t, rig, ls, serverapi.RewindRequest{CheckpointId: id, Mode: serverapi.RewindCodeAndConversation, Revision: files.Revision})
			require.Equal(t, http.StatusConflict, status, body)
			require.Contains(t, body, "rewind_files_changed")
			require.Equal(t, now, treeOf(t, a.cwd()), "nothing is restored")
			require.Equal(t, history, a.ConversationHistory())
			require.Equal(t, points, a.RewindCheckpoints())
		})
	}
}

func TestRewindPreviewIsAcceptedForItsOwnCheckpointOnly(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls := rewindSession(t, rig)
	path := filepath.Join(ls.agent.cwd(), "edit.txt")
	testhome.WriteFile(t, path, "before")
	checkpointEdits(t, ls.agent)
	first := ls.agent.RewindCheckpoints()
	second := checkpointEdits(t, ls.agent, path)
	require.Empty(t, first[0].HasChanges)
	files := previewRewind(t, rig, ls, second)
	status, _, body := acceptRewind(t, rig, ls, serverapi.RewindRequest{CheckpointId: first[0].ID, Mode: serverapi.RewindCode, Revision: files.Revision})
	require.Equal(t, http.StatusConflict, status, body)
	requireRewindContent(t, path, "after")
}

func TestRewindPreviewSaysWhyItSkipsAFile(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	for name, want := range map[string]serverapi.RewindSkipReason{
		"outside":                  serverapi.RewindSkipOutsideWorkspace,
		"linked file":              serverapi.RewindSkipNotRegular,
		"linked parent":            serverapi.RewindSkipNotRegular,
		"nested checkout":          serverapi.RewindSkipOtherCheckout,
		".agents/worktrees/a/f.go": serverapi.RewindSkipOtherCheckout,
		".agents/settings.json":    serverapi.RewindSkipProtected,
		".git/config":              serverapi.RewindSkipProtected,
		".aws/credentials":         serverapi.RewindSkipProtected,
		".mcp.json":                serverapi.RewindSkipProtected,
		"deny":                     serverapi.RewindSkipDenied,
		"ask":                      serverapi.RewindSkipDenied,
	} {
		t.Run(name, func(t *testing.T) {
			ls := rewindSession(t, rig)
			a := ls.agent
			path := filepath.Join(a.cwd(), "z", "file.txt")
			switch {
			case name == "outside":
				path = filepath.Join(t.TempDir(), "outside.txt")
			case strings.HasPrefix(name, "."):
				path = filepath.Join(a.cwd(), name)
			case name == "nested checkout":
				testhome.WriteFile(t, filepath.Join(a.cwd(), "z", ".git"), "gitdir: elsewhere")
			}
			id := checkpointEdits(t, a, path)
			switch name {
			case "linked file", "linked parent":
				from := path
				if name == "linked parent" {
					from = filepath.Dir(path)
				}
				to := filepath.Join(t.TempDir(), "target")
				require.NoError(t, os.Rename(from, to))
				require.NoError(t, os.Symlink(to, from))
			case "deny":
				a.engine.SetRules([]permissions.Rule{denyRule("WriteFile(file.txt)")})
			case "ask":
				a.engine.SetRules([]permissions.Rule{askRule("EditFile(file.txt)")})
			}
			files := previewRewind(t, rig, ls, id)
			require.Empty(t, files.Changes.Files)
			require.Equal(t, []serverapi.RewindSkippedFile{{Path: workspacePath(a.cwd(), path), Reason: want}}, files.Skipped)
			for _, mode := range []serverapi.RewindMode{serverapi.RewindCode, serverapi.RewindCodeAndConversation} {
				status, _, body := acceptRewind(t, rig, ls, serverapi.RewindRequest{CheckpointId: id, Mode: mode, Revision: files.Revision})
				require.Equal(t, http.StatusForbidden, status, "no file of it can be restored: %s", body)
			}
			requireRewindContent(t, path, "after")
			require.Len(t, a.ConversationHistory(), 1)
		})
	}
}

func TestRewindPreviewNamesEveryFile(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls := rewindSession(t, rig)
	var paths, names []string
	for i := range maxPreviewedHunks + 5 {
		names = append(names, fmt.Sprintf("file%03d.txt", i))
		paths = append(paths, filepath.Join(ls.agent.cwd(), names[i]))
		testhome.WriteFile(t, paths[i], "before")
	}
	files := previewRewind(t, rig, ls, checkpointEdits(t, ls.agent, paths...))
	var listed []string
	for i, file := range files.Changes.Files {
		listed = append(listed, file.Path)
		require.Equal(t, [2]int{1, 1}, [2]int{file.Added, file.Removed}, file.Path)
		require.Equal(t, i < maxPreviewedHunks, len(file.Hunks) > 0, file.Path)
	}
	require.Equal(t, names, listed)
	require.Zero(t, files.Changes.More)
}

func TestRewindPreviewKeepsRemoteDriveGates(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls := rewindSession(t, rig)
	id := checkpointEdits(t, ls.agent, filepath.Join(ls.agent.cwd(), "new.txt"))
	refused := func(code string) {
		t.Helper()
		status, body := remoteRequest(t, rig, http.MethodGet, "/v1/sessions/"+ls.currentId()+"/checkpoints/"+id+"/files", nil)
		require.Equal(t, http.StatusForbidden, status, string(body))
		require.Contains(t, string(body), code)
	}
	ls.agent.SetRemoteControl(false)
	refused("remote_control_off")
	ls.agent.SetRemoteControl(true)
	ls.agent.engine.SetMode(permissions.ModeBypass)
	refused("above_remote_ceiling")
	for _, mode := range []permissions.Mode{permissions.ModeReadOnly, permissions.ModePlan} {
		ls.agent.engine.SetMode(mode)
		refused("rewind_read_only")
	}
	ls.agent.engine.SetMode(permissions.ModeAcceptEdits)
	ls.agent.engine.SetRules([]permissions.Rule{denyRule("WriteFile")})
	refused("rewind_read_only")
}

func TestRewindPreviewRefusesATimelineIdThatIsAPath(t *testing.T) {
	a := newRewindTestAgent(t)
	path := filepath.Join(a.cwd(), "edit.txt")
	id := checkpointEdits(t, a, path)
	_, err := a.Rewind(t.Context(), id, serverapi.RewindCode)
	require.NoError(t, err)
	for _, id := range []string{"timeline-x/../../..", "timeline-/etc", "timeline-missing"} {
		_, err := a.rewindFiles(t.Context(), id)
		require.Error(t, err, id)
	}
}

func TestDaemonSaysItPreviewsRewinds(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	status, body := remoteRequest(t, rig, http.MethodGet, "/v1/status", nil)
	var daemon serverapi.Status
	require.Equal(t, http.StatusOK, status)
	require.NoError(t, json.Unmarshal(body, &daemon))
	require.True(t, daemon.RewindPreview)
}
