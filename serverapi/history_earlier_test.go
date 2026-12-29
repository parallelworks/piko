package serverapi

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func todoArgs(content string) string {
	return fmt.Sprintf(`{"todos":[{"content":%q,"status":"pending"}]}`, content)
}

// What a reader of the end of a history needs of what came before it: the task list it left
// pinned, the prompts the composer recalls, the image numbers already taken, and the prompt the
// turn it opens in answers.
func TestTheEndOfHistoryCarriesWhatCameBeforeIt(t *testing.T) {
	const second = "second [Image #12] [Image #9007199254740993] [Image #99999999999999999999] [Image #7"
	history := []HistoryItem{
		{Kind: "user", Text: "first [Image #3]"},
		{Kind: "tool_call", ToolName: "TodoWrite", ToolArgs: todoArgs("old")},
		{Kind: "tool_result"},
		{Kind: "user", Text: "the main session asks [Image #40]", FromMain: true},
		{Kind: "user", Text: "a scheduled run", Scheduled: &ScheduledRun{TaskId: "x"}},
		{Kind: "user", Text: "<shell-input>ls</shell-input><shell-stdout>a</shell-stdout>"},
		{Kind: "user", Text: "  <command-input>/review</command-input>"},
		{Kind: "user", Text: "[Conversation summary from automatic compaction] ..."},
		{Kind: "user", Text: ""},
		{Kind: "tool_call", ToolName: "TodoWrite", ToolArgs: todoArgs("latest")},
		{Kind: "tool_result"},
		{Kind: "tool_call", ToolName: "TodoWrite", ToolArgs: `{"todos":"not a list"}`},
		{Kind: "tool_result"},
		{Kind: "assistant", Text: "an answer naming [Image #90]"},
		{Kind: "user", Text: second},
		{Kind: "assistant", Text: "working"},
		{Kind: "assistant", Text: "still working"},
		{Kind: "user", Text: "third [Image #50]"},
	}
	assert.Nil(t, Earlier(history, 0))

	earlier := Earlier(history, 16)
	require.NotNil(t, earlier)
	assert.Equal(t, todoArgs("latest"), earlier.TodoArgs, "the last list, not arguments that hold none")
	assert.Equal(t, []string{"first [Image #3]", second}, earlier.Prompts)
	assert.Equal(t, 40, earlier.ImageSeq, "past every image a prompt before the end named")
	assert.Equal(t, second, earlier.Prompt)

	assert.Empty(t, Earlier(history, 14).Prompt, "a tail that opens on its prompt pins none")
	assert.Empty(t, Earlier(history, 4).Prompt, "nor one that opens on a scheduled run")
	assert.Equal(t, "a scheduled run", Earlier(history, 6).Prompt, "a scheduled run opens its turn, and a ! command opens none")
	ended := append(history[:16:16], HistoryItem{Kind: "turn_end", TurnEnd: &TurnEnd{}}, HistoryItem{Kind: "recap", Text: "r"})
	assert.Equal(t, second, Earlier(ended, 17).Prompt, "a turn's end before the tail leaves its prompt pinned, as the terminal pins it")
	assert.Equal(t, second, Earlier(ended, 16).Prompt)
	woke := append(ended[:17:17], HistoryItem{Kind: "notice", Text: "an agent finished"}, HistoryItem{Kind: "assistant", Text: "picking it up"})
	assert.Equal(t, second, Earlier(woke, 18).Prompt, "and so does a turn a background agent's result woke")

	subagent := []HistoryItem{{Kind: "user", Text: "look into it", FromMain: true}, {Kind: "assistant", Text: "a"}, {Kind: "assistant", Text: "b"}}
	assert.Equal(t, "look into it", Earlier(subagent, 2).Prompt, "a subagent's turn answers the main session")
	assert.Empty(t, Earlier(subagent, 2).Prompts, "which the reader did not type")

	withTodos := append(history[:16:16], HistoryItem{Kind: "tool_call", ToolName: "TodoWrite", ToolArgs: todoArgs("in the tail")}, HistoryItem{Kind: "tool_result"})
	assert.Empty(t, Earlier(withTodos, 16).TodoArgs, "the tail's own list replaces it")
	withNoList := append(history[:16:16], HistoryItem{Kind: "tool_call", ToolName: "TodoWrite", ToolArgs: "{"}, HistoryItem{Kind: "tool_result"})
	assert.Equal(t, todoArgs("latest"), Earlier(withNoList, 16).TodoArgs, "a tail call with no list leaves the earlier one pinned")
}

func TestTheEarlierPromptsLeaveOutTextNobodyTyped(t *testing.T) {
	history := []HistoryItem{{Kind: "user", Text: "/review it"}, {Kind: "user", Text: "/review what a hook wrote", Untyped: true}, {Kind: "assistant", Text: "a"}}
	earlier := Earlier(history, 3)
	assert.Equal(t, []string{"/review it"}, earlier.Prompts)
	assert.Equal(t, "/review what a hook wrote", earlier.Prompt, "its turn is still pinned under it")
}

// The composer keeps a hundred prompts and a hundred thousand characters of them, so no more is sent.
func TestTheEarlierPromptsAreCappedAsTheComposerKeepsThem(t *testing.T) {
	var history []HistoryItem
	for i := range 150 {
		history = append(history, HistoryItem{Kind: "user", Text: "prompt " + strconv.Itoa(i)}, HistoryItem{Kind: "assistant", Text: "ok"})
	}
	prompts := Earlier(history, len(history)).Prompts
	require.Len(t, prompts, 100)
	assert.Equal(t, "prompt 50", prompts[0])
	assert.Equal(t, "prompt 149", prompts[99])

	accents := strings.Repeat("é", 30_000)
	emoji := strings.Repeat("😀", 30_000)
	history = []HistoryItem{
		{Kind: "user", Text: "oldest"},
		{Kind: "user", Text: strings.Repeat("a", 15_000)},
		{Kind: "user", Text: accents},
		{Kind: "user", Text: emoji},
		{Kind: "user", Text: strings.Repeat("x", 100_001)},
		{Kind: "assistant"},
	}
	prompts = Earlier(history, len(history)).Prompts
	assert.Equal(t, []string{accents, emoji}, prompts, "a 😀 counts twice, as JavaScript counts it, and one too long for the composer is left out")
}
