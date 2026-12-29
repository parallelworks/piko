package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/parallelworks/piko/serverapi"
)

// AskAnswer answers an AskUserQuestion, one answer per question; Chat means "Chat about this", and no answers without Chat a dismissal.
type AskAnswer struct {
	Answers []serverapi.AskQuestionAnswer
	Chat    bool
	// AnsweredBy is the remote user who answered; empty for the session's owner.
	AnsweredBy string
}

// AskUserFunc presents the questions and returns the user's answers.
// It honors ctx so a cancelled turn unblocks a pending prompt.
type AskUserFunc = func(ctx context.Context, questions []serverapi.AskQuestion) (AskAnswer, error)

// AskUserTool prompts the user for input during the agent loop.
type AskUserTool struct {
	askUser AskUserFunc
}

type askUserArgs struct {
	Questions []serverapi.AskQuestion `json:"questions"`
}

const askMaxQuestions = 4

func (t *AskUserTool) Name() string { return "AskUserQuestion" }

func (t *AskUserTool) Description() string {
	return "Ask the user one to four questions and wait for their answers. Give a question options for a multiple-choice selection (the user can also write their own answer), or omit them for a free-text question. Ask related questions in one call. Use this for clarification, confirmation, or a decision you cannot make yourself. When one option is your recommendation, list it first and end its label with \"(Recommended)\"." + askPreviewNote
}

const askPreviewNote = `

Previews:
An option can carry an optional ` + "`preview`" + ` when the choice is between concrete things the user should look at side by side, such as:
- ASCII sketches of a screen layout or a component
- Code for alternative implementations
- Variants of a diagram
- Sample configurations
A preview is drawn as markdown inside a monospace box and may span several lines. Once any option has one, the question is laid out in two columns: the options listed down the left, the focused option's preview on the right. Leave previews out of a simple preference question that labels and descriptions already cover. Only single-select questions show previews; a multiSelect question ignores them.`

func (t *AskUserTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"questions": map[string]any{
				"type":        "array",
				"description": "The questions to ask, one to four.",
				"minItems":    1,
				"maxItems":    askMaxQuestions,
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"question": map[string]any{
							"type":        "string",
							"description": "The question to ask the user.",
						},
						"header": map[string]any{
							"type":        "string",
							"description": "A short label (a few words) summarizing the question.",
						},
						"multiSelect": map[string]any{
							"type":        "boolean",
							"description": "Allow selecting more than one option.",
						},
						"options": map[string]any{
							"type":        "array",
							"description": "The choices to present. Omit for a free-text question.",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"label":       map[string]any{"type": "string", "description": "What the user sees and picks for this option: a short phrase (1-5 words) that makes the choice plain."},
									"description": map[string]any{"type": "string", "description": "What picking this option means or leads to, including any trade-offs or consequences worth knowing. Describe every option of a question, or none when the labels speak for themselves."},
									"preview":     map[string]any{"type": "string", "description": "Optional content shown while this option has focus, such as a mockup, a code sample or another visual that helps the user weigh the options. The tool description says how to format it."},
								},
								"required": []string{"label"},
							},
						},
					},
					"required": []string{"question"},
				},
			},
		},
		"required": []string{"questions"},
	}
}

func (t *AskUserTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[askUserArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if err := checkAskQuestions(args.Questions); err != nil {
		return "", err
	}

	answer, err := t.askUser(ctx, args.Questions)
	if err != nil {
		if ctx.Err() != nil {
			// The turn was interrupted while the prompt was open; keep the
			// transcript clean rather than persisting a raw "context canceled".
			text := "The user interrupted before answering the question."
			if reason, ok := turnstop.Because(ctx); ok {
				text = turnstop.Interrupted(reason)
			}
			//nolint:nilerr // Interruption is represented in the tool result, not as a tool failure.
			return text, nil
		}
		//nolint:nilerr // Prompt failures are serialized into the tool result for the model.
		return fmt.Sprintf("Error getting user input: %s", err.Error()), nil
	}
	if answer.Chat {
		return askChatResult(answer.Answers), nil
	}
	if len(answer.Answers) == 0 {
		return "The user dismissed the question without answering.", nil
	}
	return askResult(args.Questions, answer.Answers), nil
}

func checkAskQuestions(questions []serverapi.AskQuestion) error {
	switch {
	case len(questions) == 0:
		return errors.New("questions is required")
	case len(questions) > askMaxQuestions:
		return fmt.Errorf("ask at most %d questions at once, and the rest in another call", askMaxQuestions)
	}
	seen := map[string]bool{}
	for _, q := range questions {
		if q.Question == "" {
			return errors.New("a question is empty")
		}
		labels := map[string]bool{}
		described := 0
		for _, o := range q.Options {
			if labels[o.Label] {
				return errAskNotUnique
			}
			labels[o.Label] = true
			if o.Description != "" {
				described++
			}
		}
		if described > 0 && described < len(q.Options) {
			return errors.New("describe every option of a question, or none of them")
		}
		if seen[q.Question] {
			return errAskNotUnique
		}
		seen[q.Question] = true
	}
	return nil
}

var errAskNotUnique = errors.New("no two questions may have the same text, and no two options of a question the same label")

// askResult tells the model each answered question with its answer, and to read a typed answer closely.
func askResult(questions []serverapi.AskQuestion, answers []serverapi.AskQuestionAnswer) string {
	pairs, typed := askAnswerPairs(questions, answers)
	switch {
	case pairs == "":
		return "The user did not answer the questions."
	case typed:
		return "The user answered: " + pairs + ". Read the answers carefully — they may request clarification, changes, or that you not proceed — and follow what they actually say."
	default:
		return "Your questions have been answered: " + pairs + ". You can now continue with these answers in mind."
	}
}

// askAnswerPairs lists each answered question as "Q"="A", with the pick's preview and the user's notes; typed reports whether any answer holds the user's own words, typed or in notes.
func askAnswerPairs(questions []serverapi.AskQuestion, answers []serverapi.AskQuestionAnswer) (pairs string, typed bool) {
	var list []string
	for i, a := range answers {
		if !a.Answered() {
			continue
		}
		typed = typed || a.Text != "" || a.Notes != ""
		pair := `"` + a.Question + `"=(no option selected)`
		if a.Chose() {
			pair = `"` + a.Question + `"="` + askResultAnswer(a) + `"`
		}
		if i < len(questions) {
			if preview := pickedPreview(questions[i], a); preview != "" {
				pair += " selected preview:\n" + preview
			}
		}
		if a.Notes != "" {
			pair += " notes: " + a.Notes
		}
		list = append(list, pair)
	}
	return strings.Join(list, ", "), typed
}

func pickedPreview(q serverapi.AskQuestion, a serverapi.AskQuestionAnswer) string {
	if !q.ShowsPreviews() || len(a.Picked) == 0 {
		return ""
	}
	for _, o := range q.Options {
		if o.Label == a.Picked[0] {
			return strings.TrimRight(o.Preview, " \t\n")
		}
	}
	return ""
}

// askResultAnswer joins an answer's parts, quoting a label that the join would make ambiguous.
func askResultAnswer(a serverapi.AskQuestionAnswer) string {
	a.Picked = slices.Clone(a.Picked)
	for i, label := range a.Picked {
		if strings.Contains(label, ", ") || strings.Contains(label, `"`) {
			a.Picked[i] = strconv.Quote(label)
		}
	}
	return a.Joined()
}

// askChatResult asks the model to talk the questions through, with what the user answered so far.
func askChatResult(answers []serverapi.AskQuestionAnswer) string {
	var b strings.Builder
	b.WriteString(serverapi.AskChatResultPrefix + " these questions before answering. They may want to add details, give context or ask you something. Ask them first what they want to go over, use what they tell you, and rework the questions if that makes sense.\n\nQuestions asked:")
	for _, a := range answers {
		b.WriteString("\n- \"" + a.Question + "\"\n  ")
		if a.Chose() {
			b.WriteString("Answer: " + a.Joined())
		} else {
			b.WriteString("(No answer provided)")
		}
		if a.Notes != "" {
			b.WriteString("\n  User notes: " + a.Notes)
		}
	}
	return b.String()
}

// askDecision keeps the person's answers on the call, so history rebuilds them without reading the result.
func askDecision(answer AskAnswer) serverapi.ToolDecision {
	dec := serverapi.ToolDecision{By: serverapi.DecisionByUser, Username: answer.AnsweredBy, Status: serverapi.DecisionApproved, Answers: answer.Answers}
	if answer.Chat {
		dec.Status = serverapi.DecisionDenied
	}
	return dec
}

// askAnswers keeps only what was asked: an answer per question, naming it, picks among its options in their order, and one pick and notes on a single-select question.
func askAnswers(questions []serverapi.AskQuestion, answer serverapi.ApprovalAnswer) []serverapi.AskQuestionAnswer {
	given := answer.Answers
	if len(given) == 0 && !answer.Chat {
		return nil
	}
	out := make([]serverapi.AskQuestionAnswer, len(questions))
	for i, q := range questions {
		out[i].Question = q.Question
		if i >= len(given) {
			continue
		}
		out[i].Text = given[i].Text
		if q.TakesNotes() {
			out[i].Notes = strings.TrimSpace(given[i].Notes)
		}
		for _, o := range q.Options {
			if slices.Contains(given[i].Picked, o.Label) && (q.MultiSelect || len(out[i].Picked) == 0) {
				out[i].Picked = append(out[i].Picked, o.Label)
			}
		}
	}
	return out
}
