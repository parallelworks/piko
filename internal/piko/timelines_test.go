package piko

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestTimelineRecoversFilesAndCheckpointsAfterNewTurnsAndReload(t *testing.T) {
	a := newRewindTestAgent(t)
	path, added := filepath.Join(a.cwd(), "edit"), filepath.Join(a.cwd(), "added")
	testhome.WriteFile(t, path, "original")
	id := checkpointEdits(t, a, path, added)
	testhome.WriteFile(t, path, "manual edits after the turn")
	require.NoError(t, os.Chmod(path, 0o751))
	before := a.ConversationHistory()
	points := a.RewindCheckpoints()
	rewound, err := a.Rewind(t.Context(), id, serverapi.RewindCodeAndConversation)
	require.NoError(t, err)
	require.NotEmpty(t, rewound.UndoID)
	requireRewindContent(t, path, "original")
	require.NoFileExists(t, added)
	require.Empty(t, a.ConversationHistory())
	require.Len(t, a.RewindCheckpoints(), 1)
	require.True(t, a.RewindCheckpoints()[0].Timeline)
	require.Equal(t, rewound.UndoID, a.RewindCheckpoints()[0].ID)

	_, err = a.RunTurn(t.Context(), "a different plan")
	require.NoError(t, err)
	other := a.ConversationHistory()
	testhome.WriteFile(t, path, "different plan")
	a.checkpoints = newCheckpointStore(a.sessionId, a.workspace)
	header, messages, active, err := LoadSession(a.sessionId)
	require.NoError(t, err)
	a.SetMessages(messages, active)
	a.SeedSessionHeader(header)
	require.Equal(t, rewound.UndoID, a.RewindCheckpoints()[1].ID)
	_, err = a.Rewind(t.Context(), rewound.UndoID, serverapi.RewindConversation)
	require.Error(t, err)
	require.Equal(t, other, a.ConversationHistory())
	switched, err := a.Rewind(t.Context(), rewound.UndoID, serverapi.RewindCodeAndConversation)
	require.NoError(t, err)
	require.Empty(t, switched.Prompt)
	require.Equal(t, 2, switched.FilesRestored)
	requireRewindContent(t, path, "manual edits after the turn")
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o751), info.Mode().Perm())
	requireRewindContent(t, added, "after")
	requireDisplayHistoryRefetch(t, a, before)
	require.Equal(t, points[0], a.RewindCheckpoints()[0])

	_, err = a.Rewind(t.Context(), switched.UndoID, serverapi.RewindCodeAndConversation)
	require.NoError(t, err)
	requireDisplayHistoryRefetch(t, a, other)
	requireRewindContent(t, path, "different plan")
	require.NoFileExists(t, added)
	_, err = a.Rewind(t.Context(), rewound.UndoID, serverapi.RewindCodeAndConversation)
	require.NoError(t, err)
	_, err = a.Rewind(t.Context(), id, serverapi.RewindCode)
	require.NoError(t, err)
	requireRewindContent(t, path, "original")
	require.NoFileExists(t, added)
}

func compactTimelineKeepingLastTurn(a *Agent) {
	provider := a.snapshotMessages()
	compacted := append([]parallelworks.ChatMessage{{Role: "user", Content: compactSummaryMarker + "\n\nsummary"}}, provider[len(provider)-2:]...)
	PersistCompaction(a.sessionId, compacted, SessionCompaction{Summary: "summary", OriginalCount: len(provider)}, nil)
	a.SetMessages(compacted, nil)
}

func TestTimelineRestoresReplacementTurnAfterRewindAndRecompaction(t *testing.T) {
	a := newRewindTestAgent(t)
	_, err := a.RunTurn(t.Context(), "before compaction")
	require.NoError(t, err)
	_, err = a.RunTurn(t.Context(), "discarded turn")
	require.NoError(t, err)
	compactTimelineKeepingLastTurn(a)
	_, err = a.Rewind(t.Context(), checkpointFor(t, a, "discarded turn"), serverapi.RewindConversation)
	require.NoError(t, err)
	_, err = a.RunTurn(t.Context(), "replacement turn")
	require.NoError(t, err)
	compactTimelineKeepingLastTurn(a)

	before, err := displayHistoryServers(a)["saved"].sessionDetail(a.sessionId)
	require.NoError(t, err)
	require.Equal(t, []string{"before compaction", "replacement turn"}, userTexts(before.History))
	rewound, err := a.Rewind(t.Context(), checkpointFor(t, a, "replacement turn"), serverapi.RewindConversation)
	require.NoError(t, err)
	_, err = a.Rewind(t.Context(), rewound.UndoID, serverapi.RewindConversation)
	require.NoError(t, err)
	requireDisplayHistoryRefetch(t, a, before.History)
}

func TestTimelineRestoresCompactedHistoryAndDisplayEntries(t *testing.T) {
	a := newRewindTestAgent(t)
	_, err := a.RunTurn(t.Context(), "before compaction")
	require.NoError(t, err)
	_, err = a.RunTurn(t.Context(), "kept prompt")
	require.NoError(t, err)
	compactTimelineKeepingLastTurn(a)
	a.recordTurnError(t.Context(), "kept prompt", "", nil, nil, os.ErrPermission)
	servers := displayHistoryServers(a)
	for _, server := range servers {
		before, err := server.sessionDetail(a.sessionId)
		require.NoError(t, err)
		require.Equal(t, []string{"before compaction", "kept prompt"}, userTexts(before.History))
		rewound, err := a.Rewind(t.Context(), checkpointFor(t, a, "kept prompt"), serverapi.RewindConversation)
		require.NoError(t, err)
		_, err = a.RunTurn(t.Context(), "alternate turn")
		require.NoError(t, err)
		other, err := server.sessionDetail(a.sessionId)
		require.NoError(t, err)
		require.Equal(t, []string{"before compaction", "alternate turn"}, userTexts(other.History))
		_, err = a.Rewind(t.Context(), rewound.UndoID, serverapi.RewindConversation)
		require.NoError(t, err)
		after, err := server.sessionDetail(a.sessionId)
		require.NoError(t, err)
		require.Equal(t, before.History, after.History)
		requireDisplayHistoryRefetch(t, a, before.History)
	}
}

func TestRemoteTimelineUndoChecksCurrentPermissions(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls := rewindSession(t, rig)
	a := ls.agent
	path := filepath.Join(a.cwd(), "edit.txt")
	testhome.WriteFile(t, path, "before")
	id := checkpointEdits(t, a, path)
	requireRemoteRewind(t, rig, ls, id, serverapi.RewindCode, 1)
	points := a.RewindCheckpoints()
	require.Len(t, points, 2)
	require.False(t, points[0].HasChanges)
	require.True(t, points[1].HasChanges)
	conn := newDaemonConn(rig.dial)
	var legacy []serverapi.RewindCheckpoint
	require.NoError(t, conn.call(t.Context(), "GET", "/v1/sessions/"+ls.currentId()+"/checkpoints", nil, &legacy))
	require.Equal(t, points[:1], legacy)
	all, err := conn.rewindCheckpoints(t.Context(), ls.currentId())
	require.NoError(t, err)
	require.Equal(t, points, all)
	a.engine.SetMode(permissions.ModeReadOnly)
	requireRemoteRewind(t, rig, ls, points[1].ID, serverapi.RewindCodeAndConversation, -1)
	requireRewindContent(t, path, "before")
	require.Equal(t, points, a.RewindCheckpoints())
	a.engine.SetMode(permissions.ModeAcceptEdits)
	requireRemoteRewind(t, rig, ls, points[1].ID, serverapi.RewindCodeAndConversation, 1)
	requireRewindContent(t, path, "after")
	require.True(t, a.RewindCheckpoints()[0].HasChanges)
}

func TestRewindReadOnlyTranscriptKeepsFilesAndHistory(t *testing.T) {
	a := newRewindTestAgent(t)
	path := filepath.Join(a.cwd(), "edit.txt")
	testhome.WriteFile(t, path, "before")
	id := checkpointEdits(t, a, path)
	before := a.ConversationHistory()
	log, err := sessionFilePath(a.sessionId)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(log, 0o400))
	t.Cleanup(func() { require.NoError(t, os.Chmod(log, 0o600)) })
	if f, err := os.OpenFile(log, os.O_WRONLY|os.O_APPEND, 0); err == nil {
		_ = f.Close()
		t.Skip("this user can write read-only files")
	}
	_, err = a.Rewind(t.Context(), id, serverapi.RewindCodeAndConversation)
	require.ErrorIs(t, err, os.ErrPermission)
	requireRewindContent(t, path, "after")
	require.Equal(t, before, a.ConversationHistory())
	require.Equal(t, id, a.RewindCheckpoints()[0].ID)
}

func TestTimelineSaveFailureLeavesWorkspaceAndConversationAlone(t *testing.T) {
	a := newRewindTestAgent(t)
	path := filepath.Join(a.cwd(), "new.txt")
	id := checkpointEdits(t, a, path)
	before := a.ConversationHistory()
	dir, err := a.checkpoints.dirPath()
	require.NoError(t, err)
	testhome.WriteFile(t, filepath.Join(dir, "timelines"), "not a directory")
	_, err = a.Rewind(t.Context(), id, serverapi.RewindCodeAndConversation)
	require.Error(t, err)
	requireRewindContent(t, path, "after")
	require.Equal(t, before, a.ConversationHistory())
	require.Equal(t, id, a.RewindCheckpoints()[0].ID)
}
