package serverapi

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func runes(r ...rune) string { return string(r) }

func jsonArgs(args map[string]string) string {
	data, _ := json.Marshal(args)
	return string(data)
}

func TestSearchingAHistoryFindsWhatItsReaderSees(t *testing.T) {
	var (
		greekUpper = runes(0x03a3, 0x038a, 0x03a3, 0x03a5, 0x03a6, 0x039f, 0x03a3)
		greekLower = runes(0x03c3, 0x03af, 0x03c3, 0x03c5, 0x03c6, 0x03bf, 0x03c2)
		japanese   = runes(0x65e5, 0x672c, 0x8a9e, 0x306e, 0x30c6, 0x30ad, 0x30b9, 0x30c8)
		katakana   = runes(0x30c6, 0x30ad, 0x30b9, 0x30c8)
		longS      = runes(0x017f)
		kelvin     = runes(0x212a)
		quote      = `"`
		newline    = runes(10)
	)
	history := []HistoryItem{
		{Kind: "user", Text: "Sisyphus pushes the " + greekUpper + " rock"},
		{Kind: "tool_call", ToolName: "Bash", ToolArgs: jsonArgs(map[string]string{"command": "grep -n " + quote + "needle" + quote + " file.go" + newline + "make test", "description": "hunt"})},
		{Kind: "tool_result", Text: "the KELVIN temperature"},
		{Kind: "tool_call", ToolName: "EditFile", ToolArgs: `{"path":"main.go","old_string":"a","new_string":"b"}`, StartLine: 4242},
		{Kind: "user", Text: "look", Images: []ImageContent{{Mime: "image/png", Data: []byte("hiddenbytes")}}},
		{Kind: "plan_view", Text: "/p.md", ToolName: "/plan", PlanBody: "the plan's body"},
		{Kind: "user", Text: "[Pasted text #1 +3 lines]", Pastes: []PasteView{{Placeholder: "[Pasted text #1 +3 lines]", Inline: true, Text: "pasted words"}}},
		{Kind: "tool_call", ToolName: "Bash", ToolArgs: `{"command":"rm -rf /"}`, Decision: &ToolDecision{By: DecisionByAutoReviewer, Status: DecisionDenied, Rationale: "too destructive", At: time.Now()}},
		{Kind: "assistant", Text: japanese},
		{Kind: "assistant", Text: longS + "trange old letters, and a Kelvin sign: " + kelvin},
		{Kind: "tool_call", ToolName: "Mystery", ToolArgs: `not json at all`},
	}
	for query, want := range map[string][]int{
		"sisyphus":                            {0},
		greekLower:                            {0},
		"needle":                              {1},
		quote + "needle" + quote + " file.go": {1},
		"file.go" + newline + "make":          {1},
		"hunt":                                {1},
		"bash":                                {1, 7},
		"command":                             nil,
		"path":                                nil,
		"kelvin":                              {2, 9},
		"main.go":                             {3},
		"4242":                                nil,
		"hiddenbytes":                         nil,
		"plan's body":                         {5},
		"pasted words":                        {6},
		"too destructive":                     {7},
		katakana:                              {8},
		"strange":                             {9},
		"sign: k":                             {9},
		kelvin + "elvin temp":                 {2},
		"json at":                             {10},
		"no such text anywhere":               nil,
	} {
		matches, truncated := SearchHistory(history, query, 100)
		assert.Equal(t, want, matches, "%q", query)
		assert.False(t, truncated, "%q", query)
	}

	var many []HistoryItem
	for i := range 30 {
		many = append(many, HistoryItem{Kind: "assistant", Text: "match " + strconv.Itoa(i)}, HistoryItem{Kind: "assistant", Text: "other"})
	}
	matches, truncated := SearchHistory(many, "MATCH", 5)
	assert.Equal(t, []int{50, 52, 54, 56, 58}, matches, "the matches nearest the end, in order")
	assert.True(t, truncated)
	matches, truncated = SearchHistory(many, "match", 30)
	assert.Len(t, matches, 30)
	assert.False(t, truncated, "exactly as many as asked for leaves none out")
}
