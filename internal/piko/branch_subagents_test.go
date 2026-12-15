package piko

import (
	"testing"
	"time"

	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func TestBranchAfterTimelineSwitchKeepsOnlyPrefixSubagents(t *testing.T) {
	a := newRewindTestAgent(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	defer s.shutdownAll("test")
	id := a.sessionId
	first := time.Now().Add(-time.Minute)
	later := first.Add(time.Second)
	child := func(task string, at time.Time) {
		t.Helper()
		cid := SubagentSessionId(id, task)
		appendLinesAt(t, cid, at, SessionMessage{Type: "session", Session: &Session{Id: cid, Model: "model", Workspace: a.workspace}}, messageLine("user", task))
	}
	child("task-1", first)
	require.NoError(t, a.saveHeader())
	prompt := parallelworks.ChatMessage{Role: "user", Content: "delegate"}
	markMessageId(&prompt)
	require.NoError(t, a.checkpoints.begin("delegate", "", 0, messageId(prompt), nil, 0))
	a.checkpoints.end()
	appendLinesAt(t, id, first, SessionMessage{Type: "message", Message: &prompt},
		SessionMessage{Type: "message", Message: &parallelworks.ChatMessage{Role: "assistant", ToolCalls: []parallelworks.ToolCall{toolCall("call", "Task")}}},
		SessionMessage{Type: "message", Message: &parallelworks.ChatMessage{Role: "tool", ToolCallID: new("call"), Content: "done" + subagentFollowUpNote("task-1")}},
		messageLine("assistant", "finished"))
	_, messages, acts, err := LoadSession(id)
	require.NoError(t, err)
	a.SetMessages(messages, acts)
	rewound, err := a.Rewind(t.Context(), a.RewindCheckpoints()[0].ID, serverapi.RewindConversation)
	require.NoError(t, err)
	child("task-2", later)
	appendLinesAt(t, SubagentSessionId(id, "task-1"), later, messageLine("assistant", "later work"))
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "[Background subagent task-2 (other) completed]"})
	_, err = a.Rewind(t.Context(), rewound.UndoID, serverapi.RewindConversation)
	require.NoError(t, err)

	branch := func(index int) string {
		t.Helper()
		fork, err := s.branchSession(id, serverapi.BranchRequest{HistoryIndex: index, Kind: "assistant", ExpectedTotal: len(a.ConversationHistory()), HistoryRevision: branchRevision(t, s, id)}, false)
		require.NoError(t, err)
		return fork.Id
	}
	require.Empty(t, ListSubagentSessionIds(branch(1)), "the Task call has no result yet")
	copyID := branch(3)
	require.Equal(t, []string{"task-1"}, ListSubagentSessionIds(copyID))
	_, copied, _, err := LoadSession(SubagentSessionId(copyID, "task-1"))
	require.NoError(t, err)
	require.Len(t, copied, 1, "the original branch boundary predates later work on the same child")

	// A new message on the restored timeline postdates both children.
	a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "task-2 is just text"})
	latest := branch(4)
	require.Equal(t, []string{"task-1"}, ListSubagentSessionIds(latest))
	_, copied, _, err = LoadSession(SubagentSessionId(latest, "task-1"))
	require.NoError(t, err)
	require.Len(t, copied, 2)
	earlier, err := s.branchSession(latest, serverapi.BranchRequest{HistoryIndex: 3, Kind: "assistant", ExpectedTotal: 5, HistoryRevision: branchRevision(t, s, latest)}, false)
	require.NoError(t, err)
	_, copied, _, err = LoadSession(SubagentSessionId(earlier.Id, "task-1"))
	require.NoError(t, err)
	require.Len(t, copied, 1, "branching again must keep the original time boundary")
	require.NoError(t, AppendDecision(id, serverapi.ToolDecision{CallId: "discarded", Status: serverapi.DecisionApproved}))
	slash, err := s.fork(t.Context(), id, serverapi.ForkRequest{RequireIdle: true}, false)
	require.NoError(t, err)
	require.Equal(t, []string{"task-1"}, ListSubagentSessionIds(slash.Id))
	header, _, _, err := LoadSession(slash.Id)
	require.NoError(t, err)
	require.NotContains(t, header.decisions, "discarded")
	require.Equal(t, []string{"task-1", "task-2"}, ListSubagentSessionIds(id))
}
