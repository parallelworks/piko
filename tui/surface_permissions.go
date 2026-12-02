package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

type (
	PermissionRules  = serverapi.PermissionRules
	PermissionRule   = serverapi.PermissionRule
	PermissionScope  = serverapi.PermissionScope
	AddedDirectory   = serverapi.AddedDirectory
	AllowedDirectory = serverapi.AllowedDirectory
)

// ruleChangeMsg is an intent to run a /permissions subcommand that changes the rules.
type ruleChangeMsg struct{ args string }

// rulesChangedMsg carries the subcommand's answer; the panel reads the rules again when it lands.
type rulesChangedMsg struct {
	result string
	err    error
}

// permissionsSurface is the Permissions panel, which /permissions opens. It reads the rules and directories once for the rule tabs and Workspace, as it opens and after each change.
type permissionsSurface struct {
	tabbedPanel
	svc PermissionsService
}

// The Permissions panel's tabs, in strip order.
const (
	permissionsDenied = iota
	permissionsAllow
	permissionsAsk
	permissionsDeny
	permissionsWorkspace
)

// newPermissionsSurface's denials are the main session's, which a child's window can't approve.
func newPermissionsSurface(ctx context.Context, svc PermissionsService, denials []ReviewDenial, main bool) *permissionsSurface {
	p := &permissionsSurface{svc: svc, name: "permissions", title: "Permissions", tabs: []tab{
		permissionsDenied:    &deniedTab{denials: denials, away: !main},
		permissionsAllow:     newRuleTab(permissions.KindAllow),
		permissionsAsk:       newRuleTab(permissions.KindAsk),
		permissionsDeny:      newRuleTab(permissions.KindDeny),
		permissionsWorkspace: &workspaceTab{ctx: ctx, svc: svc},
	}}
	p.load()
	return p
}

func (p *permissionsSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg.(type) {
	case rulesChangedMsg, dirAddedMsg:
		p.load()
	}
	return p.tabbedPanel.update(msg)
}

// load reads the rules and directories for the tabs listing them; a failed read keeps what they had.
func (p *permissionsSurface) load() {
	got, err := p.svc.PermissionRules()
	for _, t := range p.tabs {
		switch t := t.(type) {
		case *ruleTab:
			t.setRules(got, err)
		case *workspaceTab:
			t.setDirs(got, err)
		}
	}
}

// ruleKindText is what a rule tab and its dialogs say for one kind of rule.
type ruleKindText struct {
	title, head, explain, example string
}

var ruleKindTexts = map[permissions.RuleKind]ruleKindText{
	permissions.KindAllow: {
		title:   "Allow",
		head:    "pw code won't ask before using allowed tools.",
		explain: "A rule is a tool name, with what it may do in parentheses.",
		example: "Bash(git status *)",
	},
	permissions.KindAsk: {
		title:   "Ask",
		head:    "pw code will always ask for confirmation before using these tools.",
		explain: "A rule is a tool name, with what to ask about in parentheses.",
		example: "Bash(git push *)",
	},
	permissions.KindDeny: {
		title:   "Deny",
		head:    "pw code will always reject requests to use denied tools.",
		explain: "A rule is a tool name, with what it may not do in parentheses.",
		example: "Bash(git push *)",
	},
}

// ruleArgs is the /permissions arguments for verb on a rule of kind; allow is the subcommand's default.
func ruleArgs(verb string, kind permissions.RuleKind, rest string) string {
	if kind == permissions.KindAllow {
		return verb + " " + rest
	}
	return verb + " " + string(kind) + " " + rest
}

// ruleTab lists one kind of rule under a search box, after a row that adds one; enter on a rule asks to delete it.
type ruleTab struct {
	picker
	kind      permissions.RuleKind
	rules     []PermissionRule // this kind's, sorted ignoring case
	overrides []PermissionRule // the ask and deny rules, which name where one shadowing or blocking an allow rule comes from
	scopes    []PermissionScope
	loadErr   error
	shown     []PermissionRule // the add row, as an empty rule, then the rules the query matches
	height    int              // from the last render, which keys and clicks measure against
}

func newRuleTab(kind permissions.RuleKind) *ruleTab {
	return &ruleTab{picker: newPickerWithSearch(0), kind: kind}
}

func (t *ruleTab) title() string { return ruleKindTexts[t.kind].title }

func (t *ruleTab) hint() string {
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

func (t *ruleTab) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	if msg, ok := msg.(tea.KeyPressMsg); ok {
		switch t.navigate(msg, pickerNav{budget: t.rowBudget()}) {
		case pickerRefilter:
			t.refilter()
		case pickerActivate:
			return t.activate(), nil
		case pickerDismiss:
			return surfaceResult{close: true}, nil
		}
	}
	return surfaceResult{}, nil
}

func (t *ruleTab) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	clicked, took := t.listMouse(msg, row, 1+searchListTop(), t.rowBudget())
	if clicked {
		return t.activate(), nil, true
	}
	return surfaceResult{}, nil, took
}

// setRules takes this kind's rules from a read; a failed read keeps the rules it had.
func (t *ruleTab) setRules(got PermissionRules, err error) {
	t.loadErr = err
	if err == nil {
		t.rules, t.overrides, t.scopes = nil, nil, got.Scopes
		for _, r := range got.Rules {
			if r.Kind == string(t.kind) {
				t.rules = append(t.rules, r)
			}
			if r.Kind != string(permissions.KindAllow) {
				t.overrides = append(t.overrides, r)
			}
		}
		slices.SortStableFunc(t.rules, func(a, b PermissionRule) int {
			return strings.Compare(strings.ToLower(a.Rule), strings.ToLower(b.Rule))
		})
	}
	t.refilter()
}

func (t *ruleTab) refilter() {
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

func (t *ruleTab) current() (PermissionRule, bool) {
	if t.cursor < 0 || t.cursor >= len(t.shown) {
		return PermissionRule{}, false
	}
	return t.shown[t.cursor], true
}

func (t *ruleTab) activate() surfaceResult {
	r, ok := t.current()
	switch {
	case !ok:
		return surfaceResult{}
	case r.Rule == "" && len(t.scopes) == 0:
		// Unloaded rules leave no file to save to; the head says why.
		return surfaceResult{}
	case r.Rule == "":
		return surfaceResult{push: newRuleInputSurface(t.kind, t.scopes)}
	}
	return surfaceResult{push: newDeleteRuleSurface(r, t.scopes)}
}

// rowBudget is the body under the description and the search box, less the lines saying how many rows sit above and below once the list scrolls.
func (t *ruleTab) rowBudget() int {
	budget := t.height - 1 - searchListTop()
	if len(t.rows) > budget {
		budget -= 2
	}
	return max(budget, 3)
}

func (t *ruleTab) body(width, height int) string {
	t.height = height
	head := dimStyle.Render(ruleKindTexts[t.kind].head)
	if t.loadErr != nil {
		head = warnStyle.Render("Couldn't load the rules: " + t.loadErr.Error())
	}
	empty := dimStyle.Render(fmt.Sprintf("No rules match %q", t.query()))
	return truncateLine(head, width) + "\n" + searchListView(width, &t.picker, "Search rules…", t.rowBudget(), empty, func(itemIdx int, selected bool) string {
		return t.row(t.shown[itemIdx], selected && !t.onSearch())
	})
}

func (t *ruleTab) row(r PermissionRule, selected bool) string {
	text := sanitizeLabel(r.Rule)
	if r.Rule == "" {
		text = "Add a new rule…"
	}
	row := listRow(text, selected)
	if len(r.Scopes) == 0 {
		return row
	}
	row += "  " + dimStyle.Render(scopeNames(r.Scopes))
	if warning := t.warning(r); warning != "" {
		row += "  " + warnStyle.Render("⚠ "+sanitizeLabel(warning))
	}
	return row
}

// warning says why a rule can't do what it says: an allow rule a deny rule takes the tool from or an ask rule asks before, or an ask or deny rule that can match nothing.
func (t *ruleTab) warning(r PermissionRule) string {
	switch {
	case t.kind != permissions.KindAllow:
		return permissions.Unenforceable(r.Rule)
	case r.BlockedBy != "":
		return t.overrideWarning(permissions.KindDeny, "blocked by", r.BlockedBy)
	case r.ShadowedBy != "":
		return t.overrideWarning(permissions.KindAsk, "shadowed by", r.ShadowedBy)
	}
	return ""
}

// overrideWarning names the rule of kind that overrides an allow rule, and where it comes from.
func (t *ruleTab) overrideWarning(kind permissions.RuleKind, verb, rule string) string {
	warning := fmt.Sprintf("%s %s rule %q", verb, kind, rule)
	if i := slices.IndexFunc(t.overrides, func(o PermissionRule) bool { return o.Kind == string(kind) && o.Rule == rule }); i >= 0 {
		warning += " (" + scopeNames(t.overrides[i].Scopes) + ")"
	}
	return warning
}

func scopeNames(scopes []string) string {
	names := slices.Clone(scopes)
	if i := slices.Index(names, string(permissions.SourceCLI)); i >= 0 {
		// A --allowedTools rule lasts this session only, as /permissions says.
		names[i] = "this session"
	}
	return strings.Join(names, " · ")
}

// ruleInputSurface takes a new rule, then asks which settings file it goes to.
type ruleInputSurface struct {
	kind   permissions.RuleKind
	input  textinput.Model
	scopes []PermissionScope
	err    string // why the typed rule can't be saved
}

func newRuleInputSurface(kind permissions.RuleKind, scopes []PermissionScope) *ruleInputSurface {
	input := newRuleInput("")
	input.Placeholder = "Enter permission rule…"
	return &ruleInputSurface{kind: kind, input: input, scopes: scopes}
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
		return surfaceResult{close: true, push: newRuleScopeChoice(s.kind, rule, s.scopes)}, nil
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
	text := ruleKindTexts[s.kind]
	return "\n" + panelTitleStyle.Render("Add "+string(s.kind)+" permission rule") + "\n\n" +
		wrapText(text.explain, width) + "\n" +
		wrapText("For example, "+boldStyle.Render("WebFetch")+" or "+boldStyle.Render(text.example), width) + "\n\n" +
		searchBoxFocusedStyle.Width(width).Render(s.input.View()) + "\n\n" +
		hint
}

// newRuleScopeChoice asks which settings file a new rule goes to, this repository's own file first.
func newRuleScopeChoice(kind permissions.RuleKind, rule string, scopes []PermissionScope) *choiceSurface {
	var options []choiceOption
	for _, o := range []struct{ scope, label, where string }{
		{string(permissions.SourceLocal), "Project settings (local)", "Saved in "},
		{string(permissions.SourceProject), "Project settings", "Checked in at "},
		{string(permissions.SourceUser), "User settings", "Saved in "},
	} {
		if i := slices.IndexFunc(scopes, func(s PermissionScope) bool { return s.Scope == o.scope }); i >= 0 {
			options = append(options, choiceOption{o.label, o.where + sanitizeLabel(homePath(scopes[i].Path)), ruleChangeMsg{args: ruleArgs("add", kind, o.scope+" "+rule)}})
		}
	}
	return &choiceSurface{title: "Add " + string(kind) + " permission rule", subject: sanitizeLabel(rule), prompt: "Where should this rule be saved?", options: options}
}

// deleteRuleSurface asks, in a red box, before a rule or an added directory goes from every file it is in, No by default.
type deleteRuleSurface struct {
	choiceSurface
	from []string // a line for each file the rule goes from, and its --allowedTools copy
}

// fromFile names the settings file scope stands for, empty when the read named none.
func fromFile(scope string, scopes []PermissionScope) string {
	if i := slices.IndexFunc(scopes, func(s PermissionScope) bool { return s.Scope == scope }); i >= 0 {
		return "From " + sanitizeLabel(homePath(scopes[i].Path))
	}
	return ""
}

func newDeleteRuleSurface(r PermissionRule, scopes []PermissionScope) *deleteRuleSurface {
	var from []string
	cli := false
	for _, scope := range r.Scopes {
		if scope == string(permissions.SourceCLI) {
			cli = true
			continue
		}
		if line := fromFile(scope, scopes); line != "" {
			from = append(from, line)
		}
	}
	if cli {
		from = append(from, "From --allowedTools, for this session only")
	}
	return &deleteRuleSurface{
		title:   "Delete " + r.Kind + " rule?",
		subject: sanitizeLabel(r.Rule),
		prompt:  "Are you sure you want to delete this rule?",
		options: []choiceOption{{label: "Yes", intent: ruleChangeMsg{args: ruleArgs("remove", permissions.RuleKind(r.Kind), r.Rule)}}, {label: "No"}},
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

const (
	workspaceHead = "pw code can read, search and edit files in these directories without asking."
	// allowedShown caps the lines naming what approvals opened, so they never crowd out the list above.
	allowedShown = 4
)

// workspaceTab lists the working directory, then each directory added to it and a row that adds one; enter on an added one asks to remove it. Under them it names, read-only, the directories approvals opened.
type workspaceTab struct {
	picker
	ctx     context.Context
	svc     DirectoryService
	cwd     string
	dirs    []AddedDirectory
	allowed []AllowedDirectory
	scopes  []PermissionScope
	loadErr error
	width   int // from the last render, which rows fit their paths to
	height  int // from the last render, which keys and clicks measure against
}

func (*workspaceTab) title() string { return "Workspace" }

func (t *workspaceTab) hint() string {
	if _, adding := t.current(); !adding {
		return "↑/↓ move · enter remove · esc close"
	}
	return "↑/↓ move · enter add · esc close"
}

func (t *workspaceTab) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	if msg, ok := msg.(tea.KeyPressMsg); ok {
		switch t.navigate(msg, pickerNav{budget: t.rowBudget()}) {
		case pickerActivate:
			return t.activate(), nil
		case pickerDismiss:
			return surfaceResult{close: true}, nil
		}
	}
	return surfaceResult{}, nil
}

func (t *workspaceTab) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	clicked, took := t.listMouse(msg, row, t.listTop(), t.rowBudget())
	if clicked {
		return t.activate(), nil, true
	}
	return surfaceResult{}, nil, took
}

// setDirs takes the directories from a read; a failed read keeps the ones it had.
func (t *workspaceTab) setDirs(got PermissionRules, err error) {
	t.loadErr = err
	if err == nil {
		t.cwd, t.dirs, t.allowed, t.scopes = got.WorkingDirectory, got.Directories, got.Allowed, got.Scopes
	}
	t.setRows(len(t.dirs)+1, func(int) string { return "" })
}

// current is the added directory under the cursor, or adding for the row after them.
func (t *workspaceTab) current() (d AddedDirectory, adding bool) {
	if t.cursor >= 0 && t.cursor < len(t.dirs) {
		return t.dirs[t.cursor], false
	}
	return AddedDirectory{}, true
}

func (t *workspaceTab) activate() surfaceResult {
	if d, adding := t.current(); !adding {
		return surfaceResult{push: newRemoveDirSurface(d, t.scopes)}
	}
	return surfaceResult{push: newAddDirSurface(t.ctx, t.svc)}
}

// listTop is the rows above the list: the description, a blank row and the working directory.
func (t *workspaceTab) listTop() int {
	if t.cwd == "" {
		return 2
	}
	return 3
}

func (t *workspaceTab) rowBudget() int {
	budget := t.height - t.listTop() - t.allowedRows()
	if len(t.rows) > budget {
		budget -= 2
	}
	return max(budget, 3)
}

// allowedRows is the lines the approvals' section takes: a blank line, its heading and a line per directory up to allowedShown, fewer when the list above needs the room, and none when not even one directory fits.
func (t *workspaceTab) allowedRows() int {
	if len(t.allowed) == 0 {
		return 0
	}
	list := len(t.rows)
	if list > 3 {
		// The fewest rows rowBudget scrolls the list in, and its markers.
		list = 3 + 2
	}
	room := t.height - t.listTop() - list
	if room < 2+min(len(t.allowed), 2) {
		return 0
	}
	return min(2+min(len(t.allowed), allowedShown), room)
}

func (t *workspaceTab) body(width, height int) string {
	t.width, t.height = width, height
	head := dimStyle.Render(workspaceHead)
	if t.loadErr != nil {
		head = warnStyle.Render("Couldn't load the directories: " + t.loadErr.Error())
	}
	var b strings.Builder
	b.WriteString(truncateLine(head, width) + "\n\n")
	if t.cwd != "" {
		b.WriteString(oneLine(t.pathRow(t.cwd, "(Original working directory)", false), width) + "\n")
	}
	b.WriteString(listView(&t.picker, t.rowBudget(), width, "", t.row, nil))
	b.WriteString(t.allowedView())
	return b.String()
}

func (t *workspaceTab) row(i int, selected bool) string {
	if i == len(t.dirs) {
		return listRow("Add directory…", selected)
	}
	d := t.dirs[i]
	return t.pathRow(d.Path, dirScopeNames(d.Scopes), selected)
}

// pathRow cuts a long path from the middle so the dim label after it stays in view, though the path keeps half the row, past which the label is cut instead.
func (t *workspaceTab) pathRow(path, label string, selected bool) string {
	text := t.width - ansi.StringWidth(pickerPointer)
	room := max(text-2-ansi.StringWidth(label), text/2)
	return listRow(shortenPath(sanitizeLabel(homePath(path)), room), selected) + "  " + dimStyle.Render(label)
}

// allowedView lists what approvals opened, which /permissions can't take back, so no cursor lands on it.
func (t *workspaceTab) allowedView() string {
	lines := t.allowedRows() - 2
	if lines <= 0 {
		return ""
	}
	shown, more := t.allowed, 0
	if len(shown) > lines {
		shown, more = shown[:lines-1], len(shown)-(lines-1)
	}
	var b strings.Builder
	b.WriteString("\n" + dimStyle.Render(truncateLine("Allowed this session by approvals", t.width)) + "\n")
	for _, d := range shown {
		b.WriteString(oneLine(t.pathRow(d.Path, allowedAccess(d), false), t.width) + "\n")
	}
	if more > 0 {
		b.WriteString(dimStyle.Render(truncateLine(pickerNoPointer+fmt.Sprintf("… and %d more", more), t.width)) + "\n")
	}
	return b.String()
}

func allowedAccess(d AllowedDirectory) string {
	access := "read"
	if d.Edit {
		access = "read and edit"
	}
	if !d.Subtree {
		access += " · this folder only"
	}
	return access
}

// dirScopeNames are the settings files listing an added directory; none means it lasts this session only.
func dirScopeNames(scopes []string) string {
	if len(scopes) == 0 {
		return "this session"
	}
	return scopeNames(scopes)
}

// newRemoveDirSurface asks before an added directory closes for the session and leaves every settings file listing it.
func newRemoveDirSurface(d AddedDirectory, scopes []PermissionScope) *deleteRuleSurface {
	var from []string
	for _, scope := range d.Scopes {
		if line := fromFile(scope, scopes); line != "" {
			from = append(from, line)
		}
	}
	return &deleteRuleSurface{
		title:   "Remove directory from workspace?",
		subject: sanitizeLabel(homePath(d.Path)),
		prompt:  "pw code will no longer have access to files in this directory.",
		options: []choiceOption{{label: "Yes", intent: ruleChangeMsg{args: "remove dir " + quotedPath(d.Path)}}, {label: "No"}},
		cursor:  1,
		from:    from,
	}
}
