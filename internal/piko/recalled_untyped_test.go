package piko

import (
	"testing"

	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// latestMarked is whether the history marks the latest prompt untyped, as the live session, its saved file and a terminal read it.
func (turn *pastedTurn) latestMarked(t *testing.T) (serverapi.HistoryItem, bool) {
	t.Helper()
	_, stored, _, err := LoadSession(turn.id)
	require.NoError(t, err)
	var last []serverapi.HistoryItem
	for _, history := range [][]serverapi.HistoryItem{turn.ls.agent.ConversationHistory(), messagesToHistory(stored, nil), turn.runner(t, turn.id).ConversationHistory()} {
		users := userItems(history)
		require.NotEmpty(t, users)
		last = append(last, users[len(users)-1])
	}
	require.Equal(t, last[0].Untyped, last[1].Untyped)
	require.Equal(t, last[0].Untyped, last[2].Untyped)
	return last[0], last[0].Untyped
}

func TestHistoryMarksTextAPromptHookWroteThatOpensACommand(t *testing.T) {
	hook := withPromptHook(t, "s/SECRET-VALUE/REDACTED/")
	for name, content := range openings {
		t.Run(name, func(t *testing.T) {
			item, marked := sendPasted(t, "PASTE", content, hook).latestMarked(t)
			require.Contains(t, item.Text, "REDACTED")
			require.True(t, marked, item.Text)
		})
	}
	turn := sendPasted(t, "list the files", "unused", withPromptHook(t, "s/list the files/show the files/"))
	item, marked := turn.latestMarked(t)
	require.Equal(t, "show the files", item.Text)
	require.False(t, marked, "text that opens no command is recalled as it is")
}

// What the user typed stays unmarked: a command whose text a hook changed, one since removed, one the session refused and prose that no window takes for a command.
func TestHistoryLeavesTypedTextUnmarked(t *testing.T) {
	turn := sendPasted(t, "/check high PASTE", "SECRET-VALUE", withPromptHook(t, "s/SECRET-VALUE/REDACTED/"))
	requireTyped := func(text string) {
		t.Helper()
		item, marked := turn.latestMarked(t)
		require.Equal(t, text, item.Text)
		require.False(t, marked, text)
	}
	requireTyped(turn.typed)
	restore := turn.removeCommands()
	requireTyped(turn.typed)
	restore()
	for _, typed := range []string{"/review it", "/audit it", "/loop 5m check the build", "plain words", "/etc/passwd is odd", "/* a comment */ explain"} {
		turn.send(t, typed, nil, false)
		requireTyped(typed)
	}
	turn.ls.agent.recordDroppedPrompt(t.Context(), "/review "+turn.saved.Placeholder, "", nil, nil)
	requireTyped("/review " + turn.saved.Placeholder)

	child := &Agent{parentRoot: turn.ls.agent, messages: []parallelworks.ChatMessage{{Role: "user", Content: "/review it"}}}
	require.False(t, child.ConversationHistory()[0].Untyped, "a subagent takes every prompt as words, so none is recorded as a command")
}

func TestCompactionKeepsAMarkAndAddsNoneToTypedText(t *testing.T) {
	turn := sendPasted(t, "first", "unused", withPromptHook(t, "s|list the files|/review it|"))
	for _, text := range []string{"second", "third", "/review it", "list the files"} {
		turn.send(t, text, nil, false)
	}
	_, compacted, err := turn.ls.agent.CompactConversation(t.Context(), "")
	require.NoError(t, err)
	require.True(t, compacted)
	_, stored, _, err := LoadSession(turn.id)
	require.NoError(t, err)
	for _, history := range [][]serverapi.HistoryItem{turn.ls.agent.ConversationHistory(), messagesToHistory(stored, nil)} {
		users := userItems(history)
		require.GreaterOrEqual(t, len(users), 2)
		typed, written := users[len(users)-2], users[len(users)-1]
		require.Equal(t, "/review it", typed.Text)
		require.False(t, typed.Untyped)
		require.Equal(t, "/review it", written.Text)
		require.True(t, written.Untyped)
	}
}

// A window leaves a schedule's prompt out of recall by its Scheduled, whatever it opens with.
func TestHistoryNamesTheScheduleOfAPromptThatOpensACommand(t *testing.T) {
	for _, text := range []string{"!touch pasted-ran", "/clear", "/keep x"} {
		turn := sendPasted(t, "first", "unused")
		require.True(t, turn.ls.enqueueScheduled("job", text, false))
		testwait.For(t, "the scheduled turn", func() bool { return len(turn.ls.agent.RewindCheckpoints()) == 2 })
		awaitTurnsSettled(t, turn.ls)
		item, _ := turn.latestMarked(t)
		require.Equal(t, text, item.Text)
		require.NotNil(t, item.Scheduled)
	}
}
