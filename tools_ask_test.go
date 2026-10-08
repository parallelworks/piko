package code

import (
	"context"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

// The window replays a chat pick by the result's opening, so the result must keep it.
func TestAskUserChatAsksTheModelToClarify(t *testing.T) {
	tool := &AskUserTool{askUser: func(context.Context, string, string, bool, []tui.AskOption) (tui.AskAnswer, error) {
		return tui.AskAnswer{Chat: true}, nil
	}}
	got, err := tool.Execute(t.Context(), []byte(`{"question":"Which auth method?"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, serverapi.AskChatResultPrefix) || !strings.Contains(got, "Which auth method?") {
		t.Errorf("result = %q, want the clarify note naming the question", got)
	}
}
