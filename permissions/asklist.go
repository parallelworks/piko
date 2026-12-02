package permissions

import "encoding/json"

// Asklist confirms the calls its rules match in every mode that would run them, bypass and auto included.
type Asklist struct{ ruleList }

// NewAsklist parses the rules, skipping any that fail to parse.
func NewAsklist(rules []Rule) *Asklist { return &Asklist{newRuleList(KindAsk, rules)} }

// Asks says which ask rule a call matches, read as a deny rule reads it. A command too long to read in full asks, since no rule can be cleared for it.
func (a *Asklist) Asks(tool string, args json.RawMessage) (string, bool) {
	if r, ok := a.wholeTool(tool); ok {
		return AskReason(r.Raw), true
	}
	e, complete, ok := a.matchContent(tool, args)
	switch {
	case !complete:
		return "command is too long to check against the ask rules", true
	case !ok:
		return "", false
	}
	return AskReason(e.rule.Raw), true
}

// Shadows reports the ask rule on the whole tool an allow rule names, which asks before every call that rule allows.
func (a *Asklist) Shadows(allowRule string) (Rule, bool) { return a.overTool(allowRule) }

// AskReason is the confirmation reason an ask rule gives, worded as Claude Code's.
func AskReason(rule string) string { return "rule " + rule + " says to ask" }
