package piko

import (
	"context"
	"testing"

	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func requireTerminalTurnHistory(t *testing.T, a *Agent, expected []serverapi.HistoryItem) {
	t.Helper()
	require.Equal(t, expected, a.ConversationHistory())
	requireDisplayHistoryRefetch(t, a, expected)

	header, messages, activations, err := LoadSession(a.SessionId())
	require.NoError(t, err)
	resumed := NewAgent(AgentConfig{Client: a.currentClient(), Model: header.Model, Workspace: a.workspace, SessionId: a.SessionId()})
	suppressAutoName(resumed)
	t.Cleanup(func() { resumed.Close(t.Context()) })
	resumed.SetMessages(messages, activations)
	resumed.SeedSessionHeader(header)
	require.Equal(t, expected, resumed.ConversationHistory())
	requireDisplayHistoryRefetch(t, resumed, expected)

	copied := *header
	copied.Id = NewSessionId()
	require.NoError(t, SaveSession(&copied))
	require.NoError(t, AppendMessagesBulk(copied.Id, a.snapshotTranscript()))
	saved, err := (&appServer{}).sessionDetail(copied.Id)
	require.NoError(t, err)
	require.Equal(t, expected, saved.History)

	var expectedIds []string
	for _, item := range expected {
		if item.TurnId != "" {
			expectedIds = append(expectedIds, item.TurnId)
		}
	}
	for _, id := range []string{a.SessionId(), copied.Id} {
		_, entries, _, _, err := readSessionEntries(id, nil)
		require.NoError(t, err)
		var actualIds []string
		for _, entry := range entries {
			if entry.TurnId != "" {
				actualIds = append(actualIds, entry.TurnId)
			}
		}
		require.Equal(t, expectedIds, actualIds)
	}
}

func TestDisplayHistoryErrorKeepsSourceTurnAcrossPromptlessFailure(t *testing.T) {
	a, _ := claudeCompletionAgent(t)
	a.maxRetries = 1
	t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "You've hit your limit")
	ls := &liveSession{agent: a, turnId: "first-failed-turn"}
	for _, prompt := range []string{"initial prompt", ""} {
		if prompt == "" {
			ls.turnId = "promptless-failed-turn"
			history := a.ConversationHistory()
			require.Equal(t, "first-failed-turn", history[len(history)-1].TurnId)
			a.queueUserNote(userNote{text: "continue after the failed request"})
		}
		var closing []AgentStreamEvent
		for event := range ls.beginTurnStream(t.Context(), prompt, nil, nil) {
			if event, ok := event.(AgentStreamEvent); ok && (event.Type == "error" || event.Type == "done") {
				closing = append(closing, event)
			}
		}
		a.WaitForTurn()
		require.Len(t, closing, 1)
		require.Equal(t, "error", closing[0].Type)
		require.False(t, closing[0].Interrupted)
	}

	history := a.ConversationHistory()
	require.Len(t, history, 4)
	require.Equal(t, "user", history[0].Kind)
	require.Empty(t, history[0].TurnId)
	require.Equal(t, "error", history[1].Kind)
	require.Equal(t, "user", history[2].Kind)
	require.Empty(t, history[2].TurnId)
	require.Equal(t, "error", history[3].Kind)
	require.Equal(t, history[1].Text, history[3].Text)
	require.Equal(t, "first-failed-turn", history[1].TurnId)
	require.Equal(t, "promptless-failed-turn", history[3].TurnId)
	requireTerminalTurnHistory(t, a, history)
}

func TestDisplayHistoryInterruptionKeepsSourceTurn(t *testing.T) {
	setTestHome(t)
	srv, _ := stopOnRequest(t, "Once upon")
	a := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "test", SessionId: NewSessionId(), DisableTools: true})
	a.modelMetadataLoaded = true
	suppressAutoName(a)
	t.Cleanup(func() { a.Close(t.Context()) })
	ls := &liveSession{agent: a, turnId: "interrupted-turn"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var closing []AgentStreamEvent
	for event := range ls.beginTurnStream(ctx, "write a story", nil, nil) {
		if event, ok := event.(AgentStreamEvent); ok {
			if event.Type == "chunk" {
				cancel()
			}
			if event.Type == "error" || event.Type == "done" {
				closing = append(closing, event)
			}
		}
	}
	a.WaitForTurn()
	require.Len(t, closing, 1)
	require.Equal(t, "error", closing[0].Type)
	require.True(t, closing[0].Interrupted)
	history := a.ConversationHistory()
	require.NotEmpty(t, history)
	require.NotEmpty(t, history[0].MessageId)
	require.Equal(t, []serverapi.HistoryItem{
		{Kind: "user", Text: "write a story", MessageId: history[0].MessageId, ReplyId: history[0].MessageId},
		{Kind: "assistant", Text: "Once upon", ReplyId: history[0].MessageId},
		{Kind: "assistant", Text: serverapi.InterruptedMarker, TurnId: "interrupted-turn", ReplyId: history[0].MessageId},
	}, history)
	requireTerminalTurnHistory(t, a, history)
}
