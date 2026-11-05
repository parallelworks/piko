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
			{Question: "Which auth method?", Picked: []string{"OAuth"}, Notes: "with PKCE"},
			{Question: "Which regions?"},
			{Question: "Which colors?", Notes: "match the brand"},
		}}, nil
	}}
	got, err := tool.Execute(t.Context(), []byte(`{"questions":[{"question":"Which auth method?"},{"question":"Which regions?"},{"question":"Which colors?"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := "\n\nQuestions asked:\n- \"Which auth method?\"\n  Answer: OAuth\n  User notes: with PKCE\n- \"Which regions?\"\n  (No answer provided)\n- \"Which colors?\"\n  (No answer provided)\n  User notes: match the brand"; !strings.HasPrefix(got, serverapi.AskChatResultPrefix) || !strings.HasSuffix(got, want) {
		t.Errorf("result = %q, want the clarify note ending with each question and its answer so far", got)
	}
}

func TestAskAnswersKeepOnlyWhatWasAsked(t *testing.T) {
	questions := []serverapi.AskQuestion{
		{Question: "Which auth method?", Options: []serverapi.AskOption{{Label: "OAuth", Preview: "redirect, consent, token"}, {Label: "JWT"}}},
		{Question: "Which regions?", MultiSelect: true, Options: []serverapi.AskOption{{Label: "us", Preview: "us-east-1"}, {Label: "eu"}}},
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
		{"notes stay only on a question that shows previews", serverapi.ApprovalAnswer{Answers: []serverapi.AskQuestionAnswer{{Picked: []string{"JWT"}, Notes: " shorter tokens\n"}, {Picked: []string{"us"}, Notes: "multi-select shows no previews"}}},
			[]serverapi.AskQuestionAnswer{{Question: "Which auth method?", Picked: []string{"JWT"}, Notes: "shorter tokens"}, {Question: "Which regions?", Picked: []string{"us"}}}},
		{"a question left out is blank", serverapi.ApprovalAnswer{Answers: []serverapi.AskQuestionAnswer{{Picked: []string{"OAuth"}}}},
			[]serverapi.AskQuestionAnswer{{Question: "Which auth method?", Picked: []string{"OAuth"}}, {Question: "Which regions?"}}},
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

// The model hears the pick's preview back, and the user's notes with the pick or alone, read as their own words; a multi-select pick has no preview.
func TestAskUserResultCarriesThePicksPreviewAndNotes(t *testing.T) {
	const layout, regions = "Which layout?", "Which regions?"
	const args = `{"questions":[` +
		`{"question":"Which layout?","options":[{"label":"Sidebar","description":"Navigation on the left","preview":"| nav | body |\n"},{"label":"Tabs","description":"Navigation across the top"}]},` +
		`{"question":"Which regions?","multiSelect":true,"options":[{"label":"us","preview":"us-east-1"},{"label":"eu"}]}]}`
	for _, tc := range []struct {
		name    string
		answers []serverapi.AskQuestionAnswer
		want    string
	}{
		{"a pick with its preview and notes", []serverapi.AskQuestionAnswer{{Question: layout, Picked: []string{"Sidebar"}, Notes: "narrower"}, {Question: regions, Picked: []string{"us"}}},
			`The user answered: "Which layout?"="Sidebar" selected preview:` + "\n" + `| nav | body | notes: narrower, "Which regions?"="us". Read the answers carefully — they may request clarification, changes, or that you not proceed — and follow what they actually say.`},
		{"notes alone", []serverapi.AskQuestionAnswer{{Question: layout, Notes: "something in between"}, {Question: regions}},
			`The user answered: "Which layout?"=(no option selected) notes: something in between. Read the answers carefully — they may request clarification, changes, or that you not proceed — and follow what they actually say.`},
		{"a pick without a preview", []serverapi.AskQuestionAnswer{{Question: layout, Picked: []string{"Tabs"}}, {Question: regions}},
			`Your questions have been answered: "Which layout?"="Tabs". You can now continue with these answers in mind.`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := &AskUserTool{askUser: func(context.Context, []serverapi.AskQuestion) (AskAnswer, error) {
				return AskAnswer{Answers: tc.answers}, nil
			}}
			got, err := tool.Execute(t.Context(), []byte(args))
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("result = %q, want %q", got, tc.want)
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
		`{"questions":[{"question":"Which?","options":[{"label":"a","description":"first"},{"label":"b"}]}]}`,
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
