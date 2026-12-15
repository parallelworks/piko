package piko

import (
	"testing"
	"time"

	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestBranchRetainedContextAndRewind(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	defer s.shutdownAll("test")
	id, workspace := NewSessionId(), t.TempDir()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "test-model", Workspace: workspace, CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	store := newCheckpointStore(id, workspace)
	var messages []parallelworks.ChatMessage
	var records []SessionRetained
	turn := func(prompt, call, reply string, order int) {
		t.Helper()
		m := parallelworks.ChatMessage{Role: "user", Content: prompt}
		markMessageId(&m)
		require.NoError(t, store.begin(prompt, "", len(messages), messageId(m), nil, order))
		messages = append(messages, m,
			parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{toolCall(call, "AskUserQuestion")}},
			parallelworks.ChatMessage{Role: "tool", ToolCallID: new(call), Content: "result"},
			parallelworks.ChatMessage{Role: "assistant", Content: "noted"})
		dec := askDecision(AskAnswer{Answers: []serverapi.AskQuestionAnswer{{Question: "Which target?", Text: reply}}})
		dec.CallId, dec.At = call, time.Now()
		require.NoError(t, AppendDecision(id, dec))
		records = append(records,
			SessionRetained{Order: order, Source: messageId(m), Text: prompt, Complete: true},
			SessionRetained{Order: order + 1, Answer: true, Question: "Which target?", Reply: reply, Complete: true})
	}
	turn("first", "a", "staging", 0)
	turn("second", "b", "test", 5)
	turn("third", "c", "production", 7)
	// A rewind writes the retained set in bulk, instructions first, then re-emits the surviving messages.
	var retained retainedContext
	retained.replay(records)
	require.NoError(t, AppendRetained(id, append([]SessionRetained{{Reset: true}}, retained.records()...)...))
	PersistCompaction(id, messages, SessionCompaction{Summary: rewindCompaction}, nil)
	branch := func(index int, kind string, want []SessionRetained) string {
		t.Helper()
		fork, err := s.branchSession(id, serverapi.BranchRequest{HistoryIndex: index, Kind: kind, ExpectedTotal: 12, HistoryRevision: branchRevision(t, s, id)}, false)
		require.NoError(t, err)
		got, found, err := LoadRetained(fork.Id)
		require.NoError(t, err)
		require.True(t, found)
		require.ElementsMatch(t, want, got)
		return fork.Id
	}
	branch(0, "user", nil)
	branch(5, "assistant", records[:3]) // The second call has no result yet.
	branch(6, "assistant", records[:4])
	fork := branch(8, "user", records[:4])
	session, msgs, acts, err := LoadSession(fork)
	require.NoError(t, err)
	a := NewAgent(AgentConfig{Model: session.Model, Workspace: workspace})
	a.ResumeLoadedSession(t.Context(), session, msgs, acts)
	checkpoints := a.RewindCheckpoints()
	require.Len(t, checkpoints, 2)
	require.Equal(t, "second", checkpoints[0].Prompt)
	rewound, err := a.Rewind(t.Context(), checkpoints[0].ID, serverapi.RewindConversation)
	require.NoError(t, err)
	got, _, err := LoadRetained(fork)
	require.NoError(t, err)
	require.ElementsMatch(t, records[:2], got)
	_, err = a.Rewind(t.Context(), rewound.UndoID, serverapi.RewindConversation)
	require.NoError(t, err)
	got, _, err = LoadRetained(fork)
	require.NoError(t, err)
	require.ElementsMatch(t, records[:4], got)
	parent, _, err := LoadRetained(id)
	require.NoError(t, err)
	require.ElementsMatch(t, records, parent)
}

func TestBranchRetainedUnlinkedAnswers(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	seedSession(t, id, "first")
	before, after := time.Now(), time.Now().Add(time.Minute)
	first := SessionRetained{Order: 2, Text: "first", Complete: true}
	answer := SessionRetained{Order: 3, Answer: true, Question: "Where?", Reply: "staging", Complete: true}
	later := SessionRetained{Order: 4, Answer: true, Question: "Where?", Reply: "production", Complete: true}
	appendLinesAt(t, id, before, SessionMessage{Type: "retained_context", Retained: &first}, SessionMessage{Type: "retained_context", Retained: &answer}, messageLine("assistant", "noted"))
	appendLinesAt(t, id, after, SessionMessage{Type: "retained_context", Retained: &later}, messageLine("assistant", "later"))
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	defer s.shutdownAll("test")
	fork, err := s.branchSession(id, serverapi.BranchRequest{HistoryIndex: 1, Kind: "assistant", ExpectedTotal: 3, HistoryRevision: branchRevision(t, s, id)}, false)
	require.NoError(t, err)
	got, _, err := LoadRetained(fork.Id)
	require.NoError(t, err)
	require.ElementsMatch(t, []SessionRetained{first, answer}, got)
}
