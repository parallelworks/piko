package code

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// The window replays a chat pick by the result's opening, so the result must keep it.
func TestAskUserChatAsksTheModelToClarify(t *testing.T) {
	tool := &AskUserTool{askUser: func(context.Context, []serverapi.AskQuestion) (AskAnswer, error) {
		return AskAnswer{Chat: true, Answers: []serverapi.AskQuestionAnswer{
			{Question: "Which auth method?", Picked: []string{"OAuth"}},
			{Question: "Which regions?"},
		}}, nil
	}}
	got, err := tool.Execute(t.Context(), []byte(`{"questions":[{"question":"Which auth method?"},{"question":"Which regions?"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := "\n\nQuestions asked:\n- \"Which auth method?\"\n  Answer: OAuth\n- \"Which regions?\"\n  (No answer provided)"; !strings.HasPrefix(got, serverapi.AskChatResultPrefix) || !strings.HasSuffix(got, want) {
		t.Errorf("result = %q, want the clarify note ending with each question and its answer so far", got)
	}
}

// The browser's ask card reads only the single-question fields, so they repeat the first question.
func TestAskRequestRepeatsTheFirstQuestionForTheBrowser(t *testing.T) {
	questions := []serverapi.AskQuestion{
		{Question: "Which auth method?", Header: "Auth", MultiSelect: true, Options: []serverapi.AskOption{{Label: "OAuth"}}},
		{Question: "Which region?"},
	}
	got := askRequest(withToolCall(t.Context(), "call-1"), questions)
	want := serverapi.ApprovalRequest{
		Kind: serverapi.ApprovalKindAsk, CallId: "call-1", Questions: questions,
		Question: "Which auth method?", Header: "Auth", MultiSelect: true, Options: []serverapi.AskOption{{Label: "OAuth"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request = %+v, want %+v", got, want)
	}
}

func TestAskAnswersKeepOnlyWhatWasAsked(t *testing.T) {
	questions := []serverapi.AskQuestion{
		{Question: "Which auth method?", Options: []serverapi.AskOption{{Label: "OAuth"}, {Label: "JWT"}}},
		{Question: "Which regions?", MultiSelect: true, Options: []serverapi.AskOption{{Label: "us"}, {Label: "eu"}}},
	}
	for _, tc := range []struct {
		name   string
		answer serverapi.ApprovalAnswer
		want   []serverapi.AskQuestionAnswer
	}{
		{"each answer names its question", serverapi.ApprovalAnswer{Answers: []serverapi.AskQuestionAnswer{{Picked: []string{"JWT"}}, {Picked: []string{"us", "eu"}, Text: "apac too"}}},
			[]serverapi.AskQuestionAnswer{{Question: "Which auth method?", Picked: []string{"JWT"}}, {Question: "Which regions?", Picked: []string{"us", "eu"}, Text: "apac too"}}},
		{"only offered options are picked, once each, in their order, one on single-select", serverapi.ApprovalAnswer{Answers: []serverapi.AskQuestionAnswer{{Picked: []string{"JWT", "OAuth"}}, {Picked: []string{"mars", "eu", "us", "eu"}}, {Text: "a third answer"}}},
			[]serverapi.AskQuestionAnswer{{Question: "Which auth method?", Picked: []string{"OAuth"}}, {Question: "Which regions?", Picked: []string{"us", "eu"}}}},
		{"a question left out is blank", serverapi.ApprovalAnswer{Answers: []serverapi.AskQuestionAnswer{{Picked: []string{"OAuth"}}}},
			[]serverapi.AskQuestionAnswer{{Question: "Which auth method?", Picked: []string{"OAuth"}}, {Question: "Which regions?"}}},
		{"the browser's label picks it", serverapi.ApprovalAnswer{Text: "OAuth"},
			[]serverapi.AskQuestionAnswer{{Question: "Which auth method?", Picked: []string{"OAuth"}}, {Question: "Which regions?"}}},
		{"the browser's own text is typed", serverapi.ApprovalAnswer{Text: "PASETO"},
			[]serverapi.AskQuestionAnswer{{Question: "Which auth method?", Text: "PASETO"}, {Question: "Which regions?"}}},
		{"chat with nothing picked names every question", serverapi.ApprovalAnswer{Chat: true},
			[]serverapi.AskQuestionAnswer{{Question: "Which auth method?"}, {Question: "Which regions?"}}},
		{"no answer is none", serverapi.ApprovalAnswer{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := askAnswers(questions, tc.answer); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("answers = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestAskUserRefusesWhatItCannotAsk(t *testing.T) {
	tool := &AskUserTool{askUser: func(context.Context, []serverapi.AskQuestion) (AskAnswer, error) {
		t.Fatal("a refused call reached the user")
		return AskAnswer{}, nil
	}}
	for _, args := range []string{
		`{"questions":[]}`,
		`{"questions":[{"question":"1"},{"question":"2"},{"question":"3"},{"question":"4"},{"question":"5"}]}`,
		`{"questions":[{"question":""}]}`,
		`{"questions":[{"question":"Which?"},{"question":"Which?"}]}`,
		`{"questions":[{"question":"Which?","options":[{"label":"a"},{"label":"a"}]}]}`,
	} {
		if _, err := tool.Execute(t.Context(), []byte(args)); err == nil {
			t.Errorf("%s was asked, want it refused", args)
		}
	}
}

func TestAskUserResultReadsEveryAnswer(t *testing.T) {
	const auth, regions = "Which auth method?", "Which regions?"
	for _, tc := range []struct {
		name    string
		answers []serverapi.AskQuestionAnswer
		want    string
	}{
		{"options", []serverapi.AskQuestionAnswer{{Question: auth, Picked: []string{"OAuth"}}, {Question: regions, Picked: []string{"us", "eu"}}},
			`Your questions have been answered: "Which auth method?"="OAuth", "Which regions?"="us, eu". You can now continue with these answers in mind.`},
		{"typed", []serverapi.AskQuestionAnswer{{Question: auth, Picked: []string{"OAuth"}}, {Question: regions, Picked: []string{"us"}, Text: "apac too"}},
			`The user answered: "Which auth method?"="OAuth", "Which regions?"="us, apac too". Read the answers carefully — they may request clarification, changes, or that you not proceed — and follow what they actually say.`},
		{"a blank left out", []serverapi.AskQuestionAnswer{{Question: auth, Picked: []string{"OAuth"}}, {Question: regions}},
			`Your questions have been answered: "Which auth method?"="OAuth". You can now continue with these answers in mind.`},
		{"a label holding the join quoted", []serverapi.AskQuestionAnswer{{Question: auth, Picked: []string{"Yes, now", "Later"}}, {Question: regions}},
			`Your questions have been answered: "Which auth method?"=""Yes, now", Later". You can now continue with these answers in mind.`},
		{"nothing answered", []serverapi.AskQuestionAnswer{{Question: auth}, {Question: regions}}, "The user did not answer the questions."},
		{"dismissed", nil, "The user dismissed the question without answering."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := &AskUserTool{askUser: func(context.Context, []serverapi.AskQuestion) (AskAnswer, error) {
				return AskAnswer{Answers: tc.answers}, nil
			}}
			got, err := tool.Execute(t.Context(), []byte(`{"questions":[{"question":"Which auth method?"},{"question":"Which regions?"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("result = %q, want %q", got, tc.want)
			}
		})
	}
}
