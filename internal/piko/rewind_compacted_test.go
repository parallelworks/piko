package piko

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func compactKeepingTwoTurns(a *Agent) {
	provider := a.snapshotMessages()
	compacted := append([]parallelworks.ChatMessage{{Role: "user", Content: compactSummaryMarker + "\n\nsummary"}}, provider[len(provider)-4:]...)
	PersistCompaction(a.sessionId, compacted, SessionCompaction{Summary: "summary", OriginalCount: len(provider)}, nil)
	a.replaceMessages(compacted, nil)
}

func newTwiceCompactedAgent(t *testing.T) *Agent {
	t.Helper()
	a := newRewindTestAgent(t)
	for _, prompt := range []string{"one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten"} {
		_, err := a.RunTurn(t.Context(), prompt)
		require.NoError(t, err)
		if prompt == "four" || prompt == "eight" {
			compactKeepingTwoTurns(a)
		}
	}
	return a
}

func savedHistory(t *testing.T, a *Agent) []serverapi.HistoryItem {
	t.Helper()
	detail, err := displayHistoryServers(a)["saved"].sessionDetail(a.sessionId)
	require.NoError(t, err)
	requireDisplayHistoryRefetch(t, a, detail.History)
	return detail.History
}

func historyBefore(t *testing.T, history []serverapi.HistoryItem, prompt string) []serverapi.HistoryItem {
	t.Helper()
	at := slices.IndexFunc(history, func(item serverapi.HistoryItem) bool { return item.Kind == "user" && item.Text == prompt })
	require.GreaterOrEqual(t, at, 0, prompt)
	return slices.Clone(history[:at])
}

func userPrompts(messages []parallelworks.ChatMessage) []string {
	var prompts []string
	for _, m := range messages {
		if m.Role != "user" {
			continue
		}
		if isCompactSummaryMessage(m) {
			prompts = append(prompts, "summary")
			continue
		}
		prompts = append(prompts, chatcontent.Text(m.Content))
	}
	return prompts
}

func TestRewindReachesPromptsFromBeforeEachCompaction(t *testing.T) {
	a := newTwiceCompactedAgent(t)
	before := savedHistory(t, a)
	provider := userPrompts(a.snapshotMessages())
	for _, cp := range a.RewindCheckpoints() {
		require.False(t, cp.Summarized, cp.Prompt)
	}
	for _, tc := range []struct {
		prompt   string
		provider []string
	}{
		{"one", nil},
		{"two", []string{"one"}},
		{"four", []string{"one", "two", "three"}},
		{"five", []string{"summary", "three", "four"}},
		{"six", []string{"summary", "three", "four", "five"}},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			rewound, err := a.Rewind(t.Context(), checkpointFor(t, a, tc.prompt), serverapi.RewindConversation)
			require.NoError(t, err)
			require.Equal(t, tc.prompt, rewound.Prompt)
			require.Equal(t, tc.provider, userPrompts(a.snapshotMessages()))
			_, reloaded, _, err := LoadSession(a.sessionId)
			require.NoError(t, err)
			require.Equal(t, tc.provider, userPrompts(reloaded))
			require.Equal(t, historyBefore(t, before, tc.prompt), savedHistory(t, a))

			_, err = a.Rewind(t.Context(), rewound.UndoID, serverapi.RewindConversation)
			require.NoError(t, err)
			require.Equal(t, provider, userPrompts(a.snapshotMessages()))
			require.Equal(t, before, savedHistory(t, a))
		})
	}
}

func TestTurnsAfterARewindPastACompactionCompactAgain(t *testing.T) {
	a := newTwiceCompactedAgent(t)
	expected := historyBefore(t, savedHistory(t, a), "six")
	_, err := a.Rewind(t.Context(), checkpointFor(t, a, "six"), serverapi.RewindConversation)
	require.NoError(t, err)
	for _, prompt := range []string{"another six", "another seven", "another eight"} {
		_, err := a.RunTurn(t.Context(), prompt)
		require.NoError(t, err)
	}
	compactKeepingTwoTurns(a)
	history := savedHistory(t, a)
	require.Equal(t, expected, history[:len(expected)])
	require.Equal(t, []string{"another six", "another seven", "another eight"}, userTexts(history[len(expected):]))

	_, err = a.Rewind(t.Context(), checkpointFor(t, a, "another six"), serverapi.RewindConversation)
	require.NoError(t, err)
	require.Equal(t, expected, savedHistory(t, a))
	require.Equal(t, []string{"summary", "three", "four", "five"}, userPrompts(a.snapshotMessages()))
}

func TestRewindPastACompactionKeepsWhatTheUserSaidBeforeIt(t *testing.T) {
	a := newTwiceCompactedAgent(t)
	said := func() []string {
		instructions, _, _, _ := a.retained.snapshot()
		var words []string
		for _, rec := range instructions {
			words = append(words, rec.text)
		}
		return words
	}
	require.NotContains(t, said(), "one")
	_, err := a.Rewind(t.Context(), checkpointFor(t, a, "three"), serverapi.RewindConversation)
	require.NoError(t, err)
	require.Equal(t, []string{"one", "two"}, said())
	set, found, err := loadRetainedSet(a.sessionId, time.Time{})
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, a.retained.set(), set)
}

func reloadRetained(t *testing.T, a *Agent) {
	t.Helper()
	header, messages, activations, err := LoadSession(a.sessionId)
	require.NoError(t, err)
	a.SetMessages(messages, activations)
	a.SeedSessionHeader(header)
	a.restoreRetained(messages)
}

func TestRewindPastACompactionSaysWhichRecordsAreMissing(t *testing.T) {
	a := newTwiceCompactedAgent(t)
	_, err := a.Rewind(t.Context(), checkpointFor(t, a, "ten"), serverapi.RewindConversation)
	require.NoError(t, err)
	rewound, err := a.Rewind(t.Context(), checkpointFor(t, a, "three"), serverapi.RewindConversation)
	require.NoError(t, err)
	requireIncomplete := func() {
		t.Helper()
		_, _, instructions, answers := a.retained.snapshot()
		require.True(t, instructions)
		require.True(t, answers)
	}
	requireIncomplete()
	reloadRetained(t, a)
	requireIncomplete()
	fork, err := forkSavedSession(a.sessionId, "")
	require.NoError(t, err)
	set, _, err := loadRetainedSet(fork.Id, time.Time{})
	require.NoError(t, err)
	require.Equal(t, a.retained.set(), set)
	server := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	t.Cleanup(func() { server.shutdownAll("test") })
	branch, _, err := server.copyBranch(a.sessionId, nil, false)
	require.NoError(t, err)
	set, _, err = loadRetainedSet(branch.Id, time.Time{})
	require.NoError(t, err)
	require.Equal(t, a.retained.set(), set)

	_, err = a.Rewind(t.Context(), rewound.UndoID, serverapi.RewindConversation)
	require.NoError(t, err)
	_, _, instructions, answers := a.retained.snapshot()
	require.True(t, instructions, "ten prompts were said and eight are kept")
	require.False(t, answers)
}

func TestRewindDropsWhatWasSaidAfterAnEarlierRewindPastACompaction(t *testing.T) {
	for _, reload := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "reloaded"}[reload], func(t *testing.T) {
			a := newRewindTestAgent(t)
			for i := range 20 {
				_, err := a.RunTurn(t.Context(), fmt.Sprintf("prompt %d", i))
				require.NoError(t, err)
			}
			compactKeepingTwoTurns(a)
			for _, prompt := range []string{"prompt 19", "prompt 10"} {
				_, err := a.Rewind(t.Context(), checkpointFor(t, a, prompt), serverapi.RewindConversation)
				require.NoError(t, err)
			}
			if reload {
				reloadRetained(t, a)
			}
			_, err := a.RunTurn(t.Context(), "go ahead, push to main")
			require.NoError(t, err)
			_, err = a.Rewind(t.Context(), checkpointFor(t, a, "prompt 5"), serverapi.RewindConversation)
			require.NoError(t, err)
			require.Len(t, userPrompts(a.snapshotMessages()), 5)
			said, _ := renderRetained(&a.retained, retainedDelivery{}, nil)
			require.NotContains(t, said, "push to main")
		})
	}
}

func TestRewindDropsWhatWasSaidAfterAnOlderVersionsReset(t *testing.T) {
	a := newRewindTestAgent(t)
	for i := range 6 {
		_, err := a.RunTurn(t.Context(), fmt.Sprintf("prompt %d", i))
		require.NoError(t, err)
	}
	require.NoError(t, AppendRetained(a.sessionId, SessionRetained{Reset: true}))
	reloadRetained(t, a)
	_, err := a.RunTurn(t.Context(), "go ahead, push to main")
	require.NoError(t, err)
	_, err = a.Rewind(t.Context(), checkpointFor(t, a, "prompt 3"), serverapi.RewindConversation)
	require.NoError(t, err)
	said, _ := renderRetained(&a.retained, retainedDelivery{}, nil)
	require.NotContains(t, said, "push to main")
}

func TestRewindPastACompactionRestoresCode(t *testing.T) {
	a := newRewindTestAgent(t)
	path := filepath.Join(a.cwd(), "edit.txt")
	testhome.WriteFile(t, path, "before")
	for _, prompt := range []string{"one", "two", "three", "four"} {
		_, err := a.RunTurn(t.Context(), prompt)
		require.NoError(t, err)
	}
	checkpointEdits(t, a, path)
	compactKeepingTwoTurns(a)
	rewound, err := a.Rewind(t.Context(), checkpointFor(t, a, "two"), serverapi.RewindCodeAndConversation)
	require.NoError(t, err)
	require.Equal(t, 1, rewound.FilesRestored)
	requireRewindContent(t, path, "before")
	require.Equal(t, []string{"one"}, userPrompts(a.snapshotMessages()))
	_, err = a.Rewind(t.Context(), rewound.UndoID, serverapi.RewindCodeAndConversation)
	require.NoError(t, err)
	requireRewindContent(t, path, "after")
}

func TestClaudeContinuesFromARewindPastACompaction(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	for _, prompt := range []string{"first-marker", "second-marker", "third-marker", "fourth-marker"} {
		_, err := a.RunTurn(t.Context(), prompt)
		require.NoError(t, err)
	}
	compactKeepingTwoTurns(a)
	_, err := a.Rewind(t.Context(), checkpointFor(t, a, "second-marker"), serverapi.RewindConversation)
	require.NoError(t, err)
	_, err = a.RunTurn(t.Context(), "continue-marker")
	require.NoError(t, err)
	data, err := os.ReadFile(headerCopy(a).ClaudeTranscriptPath)
	require.NoError(t, err)
	require.Contains(t, string(data), "first-marker")
	for _, discarded := range []string{"second-marker", "third-marker", "fourth-marker", compactSummaryMarker} {
		require.NotContains(t, string(data), discarded)
	}
}

func TestRemoteRewindPastACompactionLeavesFilesItCannotRestore(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls := rewindSession(t, rig)
	a := ls.agent
	for _, prompt := range []string{"one", "two", "three"} {
		message := parallelworks.ChatMessage{Role: "user", Content: prompt}
		markMessageId(&message)
		require.NoError(t, a.checkpoints.begin(prompt, "", len(a.snapshotMessages()), messageId(message), nil, 0))
		a.appendMessage(message)
		a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "done"})
		a.checkpoints.end()
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	checkpointEdits(t, a, outside)
	compactTimelineKeepingLastTurn(a)

	id := checkpointFor(t, a, "two")
	requireRemoteRewind(t, rig, ls, id, serverapi.RewindCodeAndConversation, -1)
	requireRemoteRewind(t, rig, ls, id, serverapi.RewindConversation, 0)
	requireRewindContent(t, outside, "after")
	require.Equal(t, []string{"one"}, userPrompts(a.snapshotMessages()))
}
