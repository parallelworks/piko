package tui

import (
	"cmp"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/parallelworks/piko/permissions"
	"github.com/parallelworks/piko/serverapi"
)

const confirmHint = "↑/↓ navigate · enter select · esc deny"

const confirmRuleHint = "type to edit the rule · enter save · esc deny"

const confirmRuleLead = "Yes, and don't ask again for: "

const confirmTitle = "Permission approval required"

// confirmLabelWidth is where Reason and Command values start, so wrapped lines hang under them.
const confirmLabelWidth = 14

// confirmChromeLines: a blank, the title and the hint.
const confirmChromeLines = 3

// confirmReasonLines caps a reason a model-authored path can grow, so the command keeps height.
const confirmReasonLines = 4

type confirmRow uint8

const (
	confirmAllow confirmRow = iota
	confirmAllowDir
	confirmAllowSite
	confirmAllowRules
	confirmDeny
	confirmFeedback
)

type modeSource interface{ PermissionModeString() string }

// confirmPrompt takes no clicks: a background child's prompt can appear under the pointer mid-click.
type confirmPrompt struct {
	req      ConfirmRequestMsg
	agent    string
	away     string     // the asking session's name, for when it shows over another session's window
	modes    modeSource // the asking session's mode, when the request carries none
	command  string
	reason   string
	tool     string
	picker   picker
	feedback typedRow
	// ruleRow is fixed when the prompt opens so a resize cannot shift the row set under the cursor.
	ruleRow bool
	rules   textinput.Model
	ruleErr string
	waiting int
}

type confirmDecisionMsg struct {
	approved bool
	suffix   string
	agent    string
	session  string
	command  string
	callID   string
}

type stopPromptOwnerMsg struct{ session string }

func newConfirmPrompt(req ConfirmRequestMsg, away string, modes modeSource) *confirmPrompt {
	c := &confirmPrompt{
		req:      req,
		agent:    req.Agent,
		away:     away,
		modes:    modes,
		command:  sanitizePanelText(req.Command),
		reason:   sanitizePanelText(req.Reason),
		tool:     confirmToolLabel(req.Tool, req.Command, req.Reason),
		feedback: newTypedRow("", "No, and provide feedback to the agent"),
	}
	seed := confirmRuleSeed(req.Command, req.Reason)
	c.ruleRow = seed != ""
	c.rules = newRuleInput(seed)
	c.picker.setRows(len(c.rows()), func(int) string { return "" })
	return c
}

func (c *confirmPrompt) resolved() <-chan struct{} { return c.req.Done }
func (c *confirmPrompt) session() string           { return cmp.Or(c.req.Session, rootSessionID) }
func (c *confirmPrompt) keepsTranscriptLive()      {}

// chain is the session whose turn stream carried the request; out-of-band and replayed ones ride none.
func (c *confirmPrompt) chain() string {
	if c.req.Agent != "" {
		return ""
	}
	return c.req.Session
}

func (c *confirmPrompt) answerKey(msg tea.KeyPressMsg) bool {
	return key.Matches(msg, confirmKeys.choose, confirmKeys.deny)
}

func (c *confirmPrompt) cancel() { c.reply(ConfirmResult{Allowed: false}) }

// reply answers the requester; the channel is buffered, so one that already gave up never blocks it.
func (c *confirmPrompt) reply(r ConfirmResult) {
	if c.req.Result != nil {
		c.req.Result <- r
	}
}

func (c *confirmPrompt) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case promptsWaitingMsg:
		c.waiting = msg.n
	case promptShownMsg:
		// The prompt names the asker where the user is instead of moving the view there.
		if c.agent == "" && c.req.Session != "" && c.req.Session != msg.viewed {
			c.agent = c.away
		}
	case tea.KeyPressMsg:
		return c.key(msg)
	}
	return surfaceResult{}, nil
}

func (c *confirmPrompt) key(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	if key.Matches(msg, confirmKeys.page) {
		return surfaceResult{page: msg.String()}, nil
	}
	if row := c.typedRow(); row != nil && !row.navKey(msg.String()) {
		return surfaceResult{}, row.update(msg)
	}
	// On the rule row every key but navigation types into the field, so j/k edit there.
	editing := c.onRuleRow()
	typed := editing && msg.Text != ""
	switch {
	case key.Matches(msg, confirmKeys.up) && !typed:
		c.picker.moveUp()
	case key.Matches(msg, confirmKeys.down) && !typed:
		c.picker.moveDown()
	case key.Matches(msg, confirmKeys.choose):
		return c.choose()
	case key.Matches(msg, confirmKeys.deny):
		return c.decide(ConfirmResult{Allowed: false}, "")
	case editing:
		c.rules, _ = c.rules.Update(normalizeRuneKey(msg))
		c.ruleErr = ""
	}
	return surfaceResult{}, nil
}

// interrupt denies and stops the session that asked, not the one being viewed.
func (c *confirmPrompt) interrupt() (surfaceResult, tea.Cmd) {
	c.cancel()
	return surfaceResult{close: true, intent: stopPromptOwnerMsg{session: c.session()}}, nil
}

func (c *confirmPrompt) paste(text string) (surfaceResult, tea.Cmd) {
	msg := tea.PasteMsg{Content: text}
	if row := c.typedRow(); row != nil {
		return surfaceResult{}, row.update(msg)
	}
	// The rule row is a live field too, so a pasted rule goes there, never to the composer behind.
	if !c.onRuleRow() {
		return surfaceResult{}, nil
	}
	var cmd tea.Cmd
	c.rules, cmd = c.rules.Update(msg)
	c.ruleErr = ""
	return surfaceResult{}, cmd
}

func (c *confirmPrompt) choose() (surfaceResult, tea.Cmd) {
	switch c.rows()[c.picker.cursor] {
	case confirmAllow:
		return c.decide(ConfirmResult{Allowed: true}, "")
	case confirmAllowDir:
		return c.decide(ConfirmResult{Allowed: true, AllowDir: true}, "(directory whitelisted for session)")
	case confirmAllowSite:
		return c.decide(ConfirmResult{Allowed: true, AllowSite: true}, "(all actions on the site allowed for session)")
	case confirmAllowRules:
		rules := confirmRulesTyped(c.rules.Value())
		if len(rules) == 0 {
			return c.decide(ConfirmResult{Allowed: true, AllowRules: rules}, "")
		}
		if err := permissions.CheckRulesForCommand(rules, c.req.Command); err != nil {
			c.ruleErr = err.Error()
			return surfaceResult{}, nil
		}
		return c.decide(ConfirmResult{Allowed: true, AllowRules: rules}, "(rules saved for this repository)")
	case confirmDeny:
		return c.decide(ConfirmResult{Allowed: false}, "")
	}
	feedback := c.feedback.value()
	if feedback == "" {
		return surfaceResult{}, nil
	}
	// No echo here: the denied call's block shows the text, on the session that made the call.
	return c.decide(ConfirmResult{Allowed: false, DenyMessage: feedback}, "")
}

func (c *confirmPrompt) decide(r ConfirmResult, suffix string) (surfaceResult, tea.Cmd) {
	c.reply(r)
	return surfaceResult{close: true, intent: confirmDecisionMsg{
		approved: r.Allowed,
		suffix:   suffix,
		agent:    c.agent,
		session:  c.req.Session,
		command:  c.command,
		callID:   c.req.CallID,
	}}, nil
}

func (c *confirmPrompt) view(width, maxHeight int) string {
	// Sized here, as the surface keeps them: the row's width sets its height, which the command's room reads.
	c.feedback.setWidth(width)
	c.rules.SetWidth(max(width-2-lipgloss.Width(confirmRuleLead), 1))

	command := c.command
	if _, target, ok := serverapi.SplitFileConfirm(command, c.reason); ok {
		command = target
	}
	var head strings.Builder
	label := func(name string) string { return dimStyle.Render(fmt.Sprintf("%-*s", confirmLabelWidth, name)) }
	head.WriteString(label("Tool") + c.tool + "\n")
	if c.agent != "" {
		head.WriteString(label("Agent") + sanitizeLabel(c.agent) + "\n")
	}
	// The request carries the mode, as a child may clamp it tighter and its session row may not exist yet.
	mode := c.req.Mode
	if mode == "" {
		mode = c.modes.PermissionModeString()
	}
	head.WriteString(label("Mode") + mode + "\n")
	reason := clampLines(wrapPanelText(c.reason, width, confirmLabelWidth), confirmReasonLines)
	head.WriteString(label("Reason") + reason + "\n")

	var tail strings.Builder
	tail.WriteString(waitingLine(c.waiting))
	tail.WriteString("\n")
	hint := confirmHint
	for i, row := range c.rows() {
		if row == confirmFeedback {
			tail.WriteString(c.feedback.view(i == c.picker.cursor, width))
			continue
		}
		opt := c.rowLabel(row)
		switch {
		case i != c.picker.cursor:
			tail.WriteString(dimStyle.Render(listRow(opt, false)) + "\n")
		case row == confirmAllowRules:
			hint = confirmRuleHint
			if c.ruleErr != "" {
				hint = c.ruleErr + " · edit the rule or esc deny"
			}
			tail.WriteString(listRow(confirmRuleLead, true) + c.rules.View() + "\n")
		default:
			tail.WriteString(listRow(opt, true) + "\n")
		}
	}
	tail.WriteString("\n")

	// The command is the only unbounded part, so it gives way before the panel overflows.
	rows := confirmChromeLines + strings.Count(head.String(), "\n") + strings.Count(tail.String(), "\n")
	shown := clampLines(wrapPanelText(sanitizePanelText(command), width, confirmLabelWidth), max(maxHeight-rows, 2))

	field, _, _ := c.subject()
	body := head.String() + label(field) + shown + "\n" + tail.String()
	return strings.TrimSuffix(panelView(confirmTitle, body, hint, width), "\n")
}

func (c *confirmPrompt) rows() []confirmRow {
	rows := []confirmRow{confirmAllow}
	if serverapi.ConfirmGrantsDir(c.reason) {
		rows = append(rows, confirmAllowDir)
	}
	if permissions.ConfirmSite(c.reason) != "" {
		rows = append(rows, confirmAllowSite)
	}
	if c.ruleRow {
		rows = append(rows, confirmAllowRules)
	}
	return append(rows, confirmDeny, confirmFeedback)
}

func (c *confirmPrompt) typedRow() *typedRow {
	if c.rows()[c.picker.cursor] == confirmFeedback {
		return &c.feedback
	}
	return nil
}

func (c *confirmPrompt) onRuleRow() bool {
	return c.rows()[c.picker.cursor] == confirmAllowRules
}

// subject is what the prompt calls the thing it approves: its field label and the allow and deny rows.
func (c *confirmPrompt) subject() (field, allow, deny string) {
	switch _, _, file := serverapi.SplitFileConfirm(c.command, c.reason); {
	case c.tool == "Bash" || c.tool == "Monitor":
		return "Command", "Yes, allow this command", "No, deny this command"
	case c.tool == "NotebookRun":
		return "Code", "Yes, run this code", "No, don't run this code"
	case permissions.IsBrowserTool(c.tool):
		return "Action", "Yes, allow this action", "No, deny this action"
	case file:
		return "Path", "Yes, allow this once", "No, deny"
	}
	return "Call", "Yes, allow this call", "No, deny this call"
}

func (c *confirmPrompt) rowLabel(row confirmRow) string {
	switch row {
	case confirmAllow:
		_, allow, _ := c.subject()
		return allow
	case confirmAllowDir:
		_, path, _ := serverapi.SplitFileConfirm(c.command, c.reason)
		root, subtree := serverapi.GrantRoot(sanitizeLabel(path))
		if !subtree {
			return "Yes, and allow " + root + " for the session"
		}
		return "Yes, and allow " + root + " and everything under it for the session"
	case confirmAllowSite:
		return "Yes, and allow all actions on " + sanitizeLabel(permissions.ConfirmSite(c.reason)) + " for the session"
	case confirmAllowRules:
		return confirmRuleLead + c.rules.Value()
	case confirmDeny:
		_, _, deny := c.subject()
		return deny
	}
	return ""
}

// An empty seed hides the row.
func confirmRuleSeed(command, reason string) string {
	if !permissions.RuleConfirmReason(reason) {
		return ""
	}
	rules := permissions.SuggestBashRules(command)
	for i, r := range rules {
		rules[i] = strings.TrimSuffix(strings.TrimPrefix(r, "Bash("), ")")
	}
	return strings.Join(rules, ", ")
}

func confirmRulesTyped(value string) []string {
	var rules []string
	for p := range strings.SplitSeq(value, ",") {
		if p = strings.TrimSpace(p); p != "" {
			// /permissions listings and refusals name rules wrapped.
			if inner, ok := strings.CutPrefix(p, "Bash("); ok && strings.HasSuffix(inner, ")") {
				p = strings.TrimSuffix(inner, ")")
			}
			rules = append(rules, "Bash("+p+")")
		}
	}
	return rules
}

func newRuleInput(seed string) textinput.Model {
	ti := baseTextInput()
	ti.Prompt = ""
	ti.SetValue(seed)
	ti.CursorEnd()
	return ti
}
