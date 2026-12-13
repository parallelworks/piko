package code

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func execTodo(t *testing.T, args string) (string, error) {
	t.Helper()
	return (&TodoWriteTool{}).Execute(t.Context(), json.RawMessage(args))
}

func TestTodoWriteReturnsAcknowledgement(t *testing.T) {
	out, err := execTodo(t, `{"todos":[
		{"content":"Read the config","status":"completed","activeForm":"Reading the config"},
		{"content":"Fix the parser","status":"in_progress","activeForm":"Fixing the parser"},
		{"content":"Run tests","status":"pending","activeForm":"Running tests"}]}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != todoWriteAck {
		t.Errorf("result = %q, want the fixed acknowledgement", out)
	}
}

// The list replaces rather than patches, so an empty list is how the agent
// clears its plan — not an error.
func TestTodoWriteAcceptsEmptyList(t *testing.T) {
	if _, err := execTodo(t, `{"todos":[]}`); err != nil {
		t.Fatalf("empty list: %v", err)
	}
}

func TestTodoWriteRejectsTwoInProgress(t *testing.T) {
	_, err := execTodo(t, `{"todos":[
		{"content":"A","status":"in_progress","activeForm":"Doing A"},
		{"content":"B","status":"in_progress","activeForm":"Doing B"}]}`)
	if err == nil {
		t.Fatal("two in_progress todos should be rejected")
	}
	if !strings.Contains(err.Error(), "in_progress") {
		t.Errorf("error %q should name the offending status", err)
	}
}

func TestTodoWriteRejectsBadStatus(t *testing.T) {
	_, err := execTodo(t, `{"todos":[{"content":"A","status":"done","activeForm":"Doing A"}]}`)
	if err == nil {
		t.Fatal(`status "done" should be rejected`)
	}
}

const reminderPlan = `{"todos":[{"content":"Fix the parser","status":"completed","activeForm":"Fixing the parser"},{"content":"Run tests","status":"in_progress","activeForm":"Running tests"}]}`

const reminderPlanContents = "\nYour todo list currently reads:\n[1. [completed] Fix the parser\n2. [in_progress] Run tests]"

func todoStep(id, name, args string) []parallelworks.ChatMessage {
	return []parallelworks.ChatMessage{
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new(id), Type: new("function"), Function: parallelworks.FunctionCall{Name: name, Arguments: args}}}},
		{Role: "tool", ToolCallID: new(id), Content: "ok"},
	}
}

func searchSteps(n int) []parallelworks.ChatMessage {
	var out []parallelworks.ChatMessage
	for i := range n {
		out = append(out, todoStep(fmt.Sprintf("search-%d", i), "GlobSearch", `{"pattern":"*.go"}`)...)
	}
	return out
}

func TestTodoReminderAfterTenResponsesWithoutTodoWrite(t *testing.T) {
	plan := todoStep("plan", "TodoWrite", reminderPlan)
	reminded := []parallelworks.ChatMessage{todoReminderMessage(todoReminderNudge)}
	narrated := searchSteps(5)
	for i := range narrated {
		if narrated[i].Role == "assistant" {
			narrated[i].Content = "Searching"
		}
	}
	finished := todoStep("plan", "TodoWrite", `{"todos":[{"content":"Fix the parser","status":"completed","activeForm":"Fixing the parser"}]}`)
	for _, tc := range []struct {
		name    string
		history [][]parallelworks.ChatMessage
		want    string
	}{
		{"nine responses after the plan", [][]parallelworks.ChatMessage{plan, searchSteps(9)}, ""},
		{"ten responses after the plan", [][]parallelworks.ChatMessage{plan, searchSteps(10)}, todoReminderNudge + reminderPlanContents},
		{"five responses with text and a call each", [][]parallelworks.ChatMessage{plan, narrated}, todoReminderNudge + reminderPlanContents},
		{"no plan yet", [][]parallelworks.ChatMessage{searchSteps(10)}, todoReminderNudge},
		{"a finished plan", [][]parallelworks.ChatMessage{finished, searchSteps(10)}, todoReminderNudge},
		{"reminded nine responses ago", [][]parallelworks.ChatMessage{plan, searchSteps(10), reminded, searchSteps(9)}, ""},
		{"reminded ten responses ago", [][]parallelworks.ChatMessage{plan, searchSteps(10), reminded, searchSteps(10)}, todoReminderNudge + reminderPlanContents},
		{"reminded before the latest plan", [][]parallelworks.ChatMessage{reminded, plan, searchSteps(10)}, todoReminderNudge + reminderPlanContents},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := todoReminderFor(slices.Concat(tc.history...)); got != tc.want {
				t.Errorf("reminder = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTodoReminderReachesTheNextRequestOnce(t *testing.T) {
	responses := []string{sseToolCall("TodoWrite", json.RawMessage(reminderPlan))}
	for range 11 {
		responses = append(responses, sseToolCall("GlobSearch", map[string]string{"pattern": "*.go"}))
	}
	env := newHookTestEnv(t, permissions.ModeAcceptEdits, `{}`, append(responses, sseText("done"))...)
	if _, err := env.agent.RunTurn(t.Context(), "fix the parser"); err != nil {
		t.Fatal(err)
	}
	var reminded []int
	for i, request := range *env.requests {
		if strings.Contains(request, "TodoWrite has not been called for a while") {
			reminded = append(reminded, i)
		}
	}
	// Request 11 follows the tenth response since the plan; later requests carry that same history.
	if len(reminded) == 0 || reminded[0] != 11 || !strings.Contains((*env.requests)[11], "2. [in_progress] Run tests") {
		t.Fatalf("requests carrying the reminder = %v, want it first in request 11 with the plan", reminded)
	}
	count := 0
	for _, m := range env.agent.snapshotMessages() {
		if m.AdditionalProperties[todoReminderProperty] == true {
			count++
		}
	}
	if count != 1 {
		t.Errorf("history holds %d reminders, want 1", count)
	}
	for _, item := range env.agent.ConversationHistory() {
		if strings.Contains(item.Text, "has not been called for a while") {
			t.Errorf("the reminder leaked into the transcript as a %s item", item.Kind)
		}
	}
}

func openTodoNudgeStub() parallelworks.ChatMessage {
	return parallelworks.ChatMessage{Role: "user", Content: systemReminder("nudged"), AdditionalProperties: map[string]any{todoOpenAtStopProperty: true}}
}

func TestTodoOpenAtStop(t *testing.T) {
	plan := todoStep("plan", "TodoWrite", reminderPlan)
	finished := todoStep("done", "TodoWrite", `{"todos":[{"content":"Run tests","status":"completed","activeForm":"Running tests"}]}`)
	reply := []parallelworks.ChatMessage{{Role: "assistant", Content: "All done."}}
	nudged := []parallelworks.ChatMessage{openTodoNudgeStub()}
	prompt := []parallelworks.ChatMessage{{Role: "user", Content: "next task"}}
	for _, tc := range []struct {
		name    string
		history [][]parallelworks.ChatMessage
		want    bool
	}{
		{"no plan", [][]parallelworks.ChatMessage{reply}, false},
		{"open plan", [][]parallelworks.ChatMessage{plan, reply}, true},
		{"finished plan", [][]parallelworks.ChatMessage{plan, finished, reply}, false},
		{"already nudged", [][]parallelworks.ChatMessage{plan, reply, nudged, reply}, false},
		{"plan rewritten in answer to the nudge", [][]parallelworks.ChatMessage{plan, reply, nudged, plan, reply}, false},
		{"plan rewritten after a later prompt", [][]parallelworks.ChatMessage{plan, reply, nudged, reply, prompt, plan, reply}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := todoOpenAtStopFor(slices.Concat(tc.history...))
			if (got != "") != tc.want {
				t.Fatalf("nudge = %q, want one: %v", got, tc.want)
			}
			if tc.want && (!strings.Contains(got, "- [in_progress] Run tests") || strings.Contains(got, "Fix the parser")) {
				t.Errorf("nudge %q should list only the unfinished items", got)
			}
		})
	}
}

func TestOpenTodosAtStopGetOneFollowUp(t *testing.T) {
	env := newHookTestEnv(t, permissions.ModeAcceptEdits, `{}`,
		sseToolCall("TodoWrite", json.RawMessage(reminderPlan)),
		sseText("Checks pass."),
		sseToolCall("TodoWrite", json.RawMessage(`{"todos":[{"content":"Run tests","status":"completed","activeForm":"Running tests"}]}`)),
		sseText(""),
	)
	reply, err := env.agent.RunTurn(t.Context(), "fix the parser")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(*env.requests); got != 4 {
		t.Fatalf("requests = %d, want 4: the nudge earns one follow-up and the silent end needs no empty-turn nudge", got)
	}
	if !strings.Contains((*env.requests)[2], "[in_progress] Run tests") {
		t.Errorf("the request after the reply should carry the open item")
	}
	if strings.Contains((*env.requests)[3], "Your previous message was empty") {
		t.Errorf("ending silently after settling the list drew the empty-turn nudge")
	}
	if reply != "" {
		t.Errorf("reply = %q, want the silent final message", reply)
	}
	for _, item := range env.agent.ConversationHistory() {
		if strings.Contains(item.Text, "todo list still shows") {
			t.Errorf("the nudge leaked into the transcript as a %s item", item.Kind)
		}
	}
}

func TestTodoWriteRequiresBothForms(t *testing.T) {
	if _, err := execTodo(t, `{"todos":[{"content":"Run tests","status":"pending"}]}`); err == nil {
		t.Error("a todo without activeForm should be rejected")
	}
	if _, err := execTodo(t, `{"todos":[{"status":"pending","activeForm":"Running tests"}]}`); err == nil {
		t.Error("a todo without content should be rejected")
	}
}
