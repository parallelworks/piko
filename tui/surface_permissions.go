package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

type (
	PermissionRule  = serverapi.PermissionRule
	PermissionScope = serverapi.PermissionScope
)

// ruleChangeMsg is an intent to run a /permissions subcommand that changes the allow rules.
type ruleChangeMsg struct{ args string }

// rulesChangedMsg carries the subcommand's answer; the Allow tab reads the rules again when it lands.
type rulesChangedMsg struct {
	result string
	err    error
}

// permissionsSurface is the Permissions panel, which /permissions opens.
type permissionsSurface struct{ tabbedPanel }

// The Permissions panel's tabs, in strip order.
const (
	permissionsDenied = iota
	permissionsAllow
)

// newPermissionsSurface's denials are the main session's, which a child's window can't approve.
func newPermissionsSurface(svc PermissionsService, denials []ReviewDenial, main bool) *permissionsSurface {
	return &permissionsSurface{tabbedPanel{name: "permissions", title: "Permissions", tabs: []tab{
		permissionsDenied: &deniedTab{denials: denials, away: !main},
		permissionsAllow:  &allowTab{picker: newPickerWithSearch(0), svc: svc},
	}}}
}

// allowTab lists the allow rules under a search box, after a row that adds one; enter on a rule asks to delete it.
type allowTab struct {
	picker
	svc     PermissionsService
	rules   []PermissionRule // sorted, ignoring case
	scopes  []PermissionScope
	loadErr error
	shown   []PermissionRule // the add row, as an empty rule, then the rules the query matches
	height  int              // from the last render, which keys and clicks measure against
}

func (*allowTab) title() string { return "Allow" }

func (t *allowTab) hint() string {
	esc := "esc close"
	if t.query() != "" {
		esc = "esc clear"
	}
	switch r, ok := t.current(); {
	case !ok:
		return "type to filter · " + esc
	case t.onSearch():
		return "type to filter · ↓ list · " + esc
	case r.Rule == "":
		return "type to filter · ↑/↓ move · enter add · " + esc
	}
	return "type to filter · ↑/↓ move · enter delete · " + esc
}

func (t *allowTab) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch t.navigate(msg, pickerNav{budget: t.rowBudget()}) {
		case pickerRefilter:
			t.refilter()
		case pickerActivate:
			return t.activate(), nil
		case pickerDismiss:
			return surfaceResult{close: true}, nil
		}
	case tabShownMsg, rulesChangedMsg:
		t.reload()
	}
	return surfaceResult{}, nil
}

func (t *allowTab) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	clicked, took := t.listMouse(msg, row, 1+searchListTop(), t.rowBudget())
	if clicked {
		return t.activate(), nil, true
	}
	return surfaceResult{}, nil, took
}

// reload reads the rules again; a failed read keeps the rules it had.
func (t *allowTab) reload() {
	got, err := t.svc.PermissionRules()
	t.loadErr = err
	if err == nil {
		t.rules, t.scopes = got.Rules, got.Scopes
		slices.SortStableFunc(t.rules, func(a, b PermissionRule) int {
			return strings.Compare(strings.ToLower(a.Rule), strings.ToLower(b.Rule))
		})
	}
	t.refilter()
}

func (t *allowTab) refilter() {
	t.shown = nil
	q := strings.ToLower(t.query())
	if q == "" {
		t.shown = append(t.shown, PermissionRule{})
	}
	for _, r := range t.rules {
		if strings.Contains(strings.ToLower(r.Rule), q) {
			t.shown = append(t.shown, r)
		}
	}
	t.setRows(len(t.shown), func(int) string { return "" })
}

func (t *allowTab) current() (PermissionRule, bool) {
	if t.cursor < 0 || t.cursor >= len(t.shown) {
		return PermissionRule{}, false
	}
	return t.shown[t.cursor], true
}

func (t *allowTab) activate() surfaceResult {
	r, ok := t.current()
	switch {
	case !ok:
		return surfaceResult{}
	case r.Rule == "" && len(t.scopes) == 0:
		// Unloaded rules leave no file to save to; the head says why.
		return surfaceResult{}
	case r.Rule == "":
		return surfaceResult{push: newRuleInputSurface(t.scopes)}
	}
	return surfaceResult{push: newDeleteRuleSurface(r, t.scopes)}
}

// rowBudget is the body under the description and the search box, less the lines saying how many rows sit above and below once the list scrolls.
func (t *allowTab) rowBudget() int {
	budget := t.height - 1 - searchListTop()
	if len(t.rows) > budget {
		budget -= 2
	}
	return max(budget, 3)
}

func (t *allowTab) body(width, height int) string {
	t.height = height
	head := dimStyle.Render("pw code won't ask before using allowed tools.")
	if t.loadErr != nil {
		head = warnStyle.Render("Couldn't load the rules: " + t.loadErr.Error())
	}
	empty := dimStyle.Render(fmt.Sprintf("No rules match %q", t.query()))
	return truncateLine(head, width) + "\n" + searchListView(width, &t.picker, "Search rules…", t.rowBudget(), empty, func(itemIdx int, selected bool) string {
		return allowRow(t.shown[itemIdx], selected && !t.onSearch())
	})
}

func allowRow(r PermissionRule, selected bool) string {
	text := sanitizeLabel(r.Rule)
	if r.Rule == "" {
		text = "Add a new rule…"
	}
	row := listRow(text, selected)
	if len(r.Scopes) == 0 {
		return row
	}
	names := slices.Clone(r.Scopes)
	if i := slices.Index(names, string(permissions.SourceCLI)); i >= 0 {
		// A --allowedTools rule lasts this session only, as /permissions says.
		names[i] = "this session"
	}
	return row + "  " + dimStyle.Render(strings.Join(names, " · "))
}

// ruleInputSurface takes a new allow rule, then asks which settings file it goes to.
type ruleInputSurface struct {
	input  textinput.Model
	scopes []PermissionScope
	err    string // why the typed rule can't be saved
}

func newRuleInputSurface(scopes []PermissionScope) *ruleInputSurface {
	input := newRuleInput("")
	input.Placeholder = "Enter permission rule…"
	return &ruleInputSurface{input: input, scopes: scopes}
}

func (s *ruleInputSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return surfaceResult{}, nil
	}
	switch {
	case key.Matches(keyMsg, pickerKeys.dismiss):
		return surfaceResult{close: true}, nil
	case key.Matches(keyMsg, pickerKeys.confirm):
		rule := strings.TrimSpace(s.input.Value())
		if rule == "" {
			return surfaceResult{}, nil
		}
		if _, err := permissions.ParseEntry(rule); err != nil {
			s.err = err.Error()
			return surfaceResult{}, nil
		}
		return surfaceResult{close: true, push: newRuleScopeChoice(rule, s.scopes)}, nil
	}
	s.err = ""
	var cmd tea.Cmd
	s.input, cmd = s.input.Update(normalizeRuneKey(keyMsg))
	return surfaceResult{}, cmd
}

// paste keeps a pasted rule out of the composer behind.
func (s *ruleInputSurface) paste(text string) (surfaceResult, tea.Cmd) {
	s.err = ""
	var cmd tea.Cmd
	s.input, cmd = s.input.Update(tea.PasteMsg{Content: text})
	return surfaceResult{}, cmd
}

func (s *ruleInputSurface) view(width, _ int) string {
	s.input.SetWidth(max(width-searchBoxFocusedStyle.GetHorizontalFrameSize(), 1))
	hint := dimStyle.Render("enter continue · esc back")
	if s.err != "" {
		hint = errorStyle.Render(wrapText(sanitizeLabel(s.err), width)) + "\n" + dimStyle.Render("edit the rule or esc back")
	}
	return "\n" + panelTitleStyle.Render("Add allow permission rule") + "\n\n" +
		wrapText("A rule is a tool name, with what it may do in parentheses.", width) + "\n" +
		wrapText("For example, "+boldStyle.Render("WebFetch")+" or "+boldStyle.Render("Bash(git status *)"), width) + "\n\n" +
		searchBoxFocusedStyle.Width(width).Render(s.input.View()) + "\n\n" +
		hint
}

// newRuleScopeChoice asks which settings file a new allow rule goes to, this repository's own file first.
func newRuleScopeChoice(rule string, scopes []PermissionScope) *choiceSurface {
	var options []choiceOption
	for _, o := range []struct{ scope, label, where string }{
		{string(permissions.SourceLocal), "Project settings (local)", "Saved in "},
		{string(permissions.SourceProject), "Project settings", "Checked in at "},
		{string(permissions.SourceUser), "User settings", "Saved in "},
	} {
		if i := slices.IndexFunc(scopes, func(s PermissionScope) bool { return s.Scope == o.scope }); i >= 0 {
			options = append(options, choiceOption{o.label, o.where + sanitizeLabel(homePath(scopes[i].Path)), ruleChangeMsg{args: "add " + o.scope + " " + rule}})
		}
	}
	return &choiceSurface{title: "Add allow permission rule", subject: sanitizeLabel(rule), prompt: "Where should this rule be saved?", options: options}
}

// deleteRuleSurface asks, in a red box, before a rule goes from every file it is in, No by default.
type deleteRuleSurface struct {
	choiceSurface
	from []string // a line for each file the rule goes from, and its --allowedTools copy
}

func newDeleteRuleSurface(r PermissionRule, scopes []PermissionScope) *deleteRuleSurface {
	var from []string
	cli := false
	for _, scope := range r.Scopes {
		if scope == string(permissions.SourceCLI) {
			cli = true
			continue
		}
		if i := slices.IndexFunc(scopes, func(s PermissionScope) bool { return s.Scope == scope }); i >= 0 {
			from = append(from, "From "+sanitizeLabel(homePath(scopes[i].Path)))
		}
	}
	if cli {
		from = append(from, "From --allowedTools, for this session only")
	}
	return &deleteRuleSurface{
		title:   "Delete allow rule?",
		subject: sanitizeLabel(r.Rule),
		prompt:  "Are you sure you want to delete this rule?",
		options: []choiceOption{{label: "Yes", intent: ruleChangeMsg{args: "remove " + r.Rule}}, {label: "No"}},
		cursor:  1,
		from:    from,
	}
}

func (s *deleteRuleSurface) view(width, _ int) string {
	inner := max(width-dangerBoxStyle.GetHorizontalFrameSize(), 1)
	details := []string{boldStyle.Render(subjectText(s.subject, inner-2))}
	for _, line := range s.from {
		details = append(details, dimStyle.Render(wrapText(line, inner-2)))
	}
	box := errorStyle.Render(wrapText(s.title, inner)) + "\n\n" +
		indentLines(strings.Join(details, "\n"), "  ") + "\n\n" +
		wrapText(s.prompt, inner) + "\n\n" +
		strings.TrimSuffix(s.optionsView(inner), "\n")
	return "\n" + dangerBoxStyle.Width(width).Render(box) + "\n\n" + dimStyle.Render(choiceHint)
}
