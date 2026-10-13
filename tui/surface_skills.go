package tui

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

type (
	SkillsStatus = serverapi.SkillsStatus
	SkillInfo    = serverapi.SkillInfo
)

// skillsChangedMsg carries a /skills subcommand's answer once a browser action has changed a skill.
type skillsChangedMsg struct {
	result string
	err    error
}

func skillsCommandCmd(ctx context.Context, svc SkillsService, args string) tea.Cmd {
	return func() tea.Msg {
		result, err := svc.HandleSlashCommand(ctx, "skills", args)
		return skillsChangedMsg{result: result, err: err}
	}
}

// skillsSurface is /skills: a searchable list whose rows switch on and off, and a skill's details with its actions.
type skillsSurface struct {
	picker
	ctx          context.Context
	svc          SkillsService
	status       SkillsStatus
	loadErr      error       // why the last load failed; the list keeps what it had
	shown        []SkillInfo // the rows the query matches, in order
	byTokens     bool
	detail       bool
	actionCursor int        // -1 while ↑/↓ scroll the details, before they reach the actions
	info         lineScroll // the details above the actions
	infoRows     int        // the lines the details had at the last render
	note         string     // the last change's answer, or why a row can't change
	// From the last render, which the list's row budget measures against.
	width, maxHeight int
}

func newSkillsSurface(ctx context.Context, svc SkillsService) *skillsSurface {
	s := &skillsSurface{picker: newPickerWithSearch(0), ctx: ctx, svc: svc}
	s.reload()
	return s
}

func (*skillsSurface) id() string { return "skills" }

func (s *skillsSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return s.handleKey(msg)
	case skillsChangedMsg:
		s.note = msg.result
		if msg.err != nil {
			s.note = "Error: " + msg.err.Error()
		}
		s.reload()
	case CommandsChangedMsg:
		// A skill changed in another window, or the session that loads them now exists.
		s.reload()
	}
	return surfaceResult{}, nil
}

func (s *skillsSurface) handleKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	if s.detail {
		return s.detailKey(msg)
	}
	if s.onList() {
		switch {
		case key.Matches(msg, skillsKeys.toggle):
			return surfaceResult{}, s.toggle()
		case key.Matches(msg, skillsKeys.details):
			if _, ok := s.current(); ok {
				s.detail, s.actionCursor, s.info = true, -1, lineScroll{}
			}
			return surfaceResult{}, nil
		case key.Matches(msg, skillsKeys.sort):
			s.byTokens = !s.byTokens
			s.resetTop()
			s.refilter()
			return surfaceResult{}, nil
		case key.Matches(msg, skillsKeys.search):
			s.focus = 0
			return surfaceResult{}, nil
		case typedRune(msg) != "":
			// Typing jumps into the search box, where t and space are text.
			s.focus = 0
		}
	}
	switch s.navigate(msg, pickerNav{budget: s.rowBudget()}) {
	case pickerRefilter:
		s.refilter()
	case pickerDismiss:
		return surfaceResult{close: true}, nil
	}
	return surfaceResult{}, nil
}

func (s *skillsSurface) detailKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	sk, ok := s.current()
	if !ok {
		s.detail = false
		return surfaceResult{}, nil
	}
	actions := skillActions(sk)
	switch {
	case key.Matches(msg, browserKeys.back):
		s.detail = false
	case key.Matches(msg, browserKeys.close):
		return surfaceResult{close: true}, nil
	case key.Matches(msg, browserKeys.page):
		if s.info.limit == 0 {
			return surfaceResult{page: msg.String()}, nil
		}
		if msg.String() == "pgup" {
			s.info.move(-s.infoRows)
		} else {
			s.info.move(s.infoRows)
		}
	case key.Matches(msg, browserKeys.up):
		if s.actionCursor >= 0 {
			s.actionCursor--
		} else {
			s.info.move(-1)
		}
	case key.Matches(msg, browserKeys.down):
		if s.actionCursor < 0 && s.info.offset < s.info.limit {
			s.info.move(1)
		} else {
			s.actionCursor = min(s.actionCursor+1, len(actions)-1)
		}
	case key.Matches(msg, pickerKeys.confirm) && s.actionCursor >= 0 && s.actionCursor < len(actions):
		return surfaceResult{}, s.change(strings.ToLower(actions[s.actionCursor]), sk)
	}
	return surfaceResult{}, nil
}

func (s *skillsSurface) toggle() tea.Cmd {
	sk, ok := s.current()
	switch {
	case !ok:
		return nil
	case sk.Command:
		s.note = "A custom command can't be turned off."
		return nil
	case sk.Disabled:
		return s.change("enable", sk)
	default:
		return s.change("disable", sk)
	}
}

// change runs a /skills subcommand on sk. A switch shows at once, so a second press before the answer switches back.
func (s *skillsSurface) change(verb string, sk SkillInfo) tea.Cmd {
	s.note = ""
	if verb == "enable" || verb == "disable" {
		s.status.Skills = slices.Clone(s.status.Skills)
		if i := slices.IndexFunc(s.status.Skills, named(sk.Name)); i >= 0 {
			s.status.Skills[i].Disabled = verb == "disable"
		}
		s.refilter()
	}
	return skillsCommandCmd(s.ctx, s.svc, verb+" "+sk.Name)
}

// skillActions are the changes a skill's details offer; a custom command can only change its trust.
func skillActions(sk SkillInfo) []string {
	var actions []string
	switch {
	case sk.Command:
	case sk.Disabled:
		actions = append(actions, "Enable")
	default:
		actions = append(actions, "Disable")
	}
	switch sk.Trust {
	case serverapi.SkillTrustRequired:
		actions = append(actions, "Trust")
	case serverapi.SkillTrustSaved:
		actions = append(actions, "Untrust")
	}
	return actions
}

// matching is the skills the query matches, by source then name, or by their cost to the model's context.
func (s *skillsSurface) matching() []SkillInfo {
	q := strings.ToLower(s.query())
	matches := func(text string) bool { return strings.Contains(strings.ToLower(text), q) }
	var rows []SkillInfo
	for _, sk := range s.status.Skills {
		if matches(sk.Name) || matches(sk.Description) || matches(skillSourceLabel(sk)) {
			rows = append(rows, sk)
		}
	}
	slices.SortStableFunc(rows, func(a, b SkillInfo) int {
		if s.byTokens {
			return cmp.Or(cmp.Compare(b.Tokens, a.Tokens), cmp.Compare(a.Name, b.Name))
		}
		return cmp.Or(cmp.Compare(skillSourceLabel(a), skillSourceLabel(b)), cmp.Compare(a.Name, b.Name))
	})
	return rows
}

// reload reads the skills again and keeps the cursor on the skill it was on, wherever that now sorts.
func (s *skillsSurface) reload() {
	selected, had := s.current()
	status, err := s.svc.SkillsStatus()
	s.loadErr = err
	if err == nil {
		s.status = status
	}
	s.refilter()
	if !had {
		return
	}
	if i := slices.IndexFunc(s.shown, named(selected.Name)); i >= 0 {
		s.cursor = i
		s.followCursor(s.rowBudget())
	} else {
		// Its details must not go on showing whichever skill took its row.
		s.detail = false
	}
}

// named matches a row by name, which is unique: the status drops a custom command a skill shadows.
func named(name string) func(SkillInfo) bool {
	return func(sk SkillInfo) bool { return sk.Name == name }
}

func (s *skillsSurface) refilter() {
	s.shown = s.matching()
	s.setRows(len(s.shown), func(int) string { return "" })
}

func (s *skillsSurface) current() (SkillInfo, bool) {
	if s.cursor < 0 || s.cursor >= len(s.shown) {
		return SkillInfo{}, false
	}
	return s.shown[s.cursor], true
}

func skillSourceLabel(sk SkillInfo) string {
	if sk.Command {
		return sk.Source + " command"
	}
	return sk.Source
}

// skillFacts are a row's dim notes: who can invoke it, where it comes from, its trust and its context cost.
func skillFacts(sk SkillInfo) []string {
	var facts []string
	switch {
	case sk.Reserved:
		facts = append(facts, "reserved name")
	case sk.Disabled || sk.Command:
	case !sk.UserInvocable && (!sk.ModelInvocable || sk.OverModelLimit):
		facts = append(facts, "not invocable")
	case !sk.UserInvocable:
		facts = append(facts, "model-only")
	case !sk.ModelInvocable:
		facts = append(facts, "user-only")
	case sk.OverModelLimit:
		facts = append(facts, "over the model's limit")
	}
	facts = append(facts, skillSourceLabel(sk))
	switch sk.Trust {
	case serverapi.SkillTrustRequired:
		facts = append(facts, "needs trust")
	case serverapi.SkillTrustSaved, serverapi.SkillTrustImplicit:
		facts = append(facts, "trusted")
	}
	if !sk.Command {
		facts = append(facts, skillTokens(sk.Tokens)+" tok")
	}
	return facts
}

// skillTokens rounds an estimate to tens, as "~340" or "~1.2k"; under 20 reads "< 20".
func skillTokens(n int) string {
	switch {
	case n < 20:
		return "< 20"
	case n < 1000:
		return fmt.Sprintf("~%d", (n+5)/10*10)
	}
	return "~" + strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1000), ".0") + "k"
}

func skillRow(sk SkillInfo, nameWidth, width int, selected bool) string {
	marker, name := "  ", truncateLine(sk.Name, nameWidth)
	pad := strings.Repeat(" ", nameWidth-lipgloss.Width(name))
	if selected {
		marker, name = boldStyle.Render("> "), boldStyle.Render(name)
	}
	icon := successStyle.Render("✔")
	if sk.Disabled {
		icon = dimStyle.Render("◯")
	}
	return truncateLine(marker+icon+" "+name+pad+"   "+dimStyle.Render(strings.Join(skillFacts(sk), " · ")), width)
}

func (s *skillsSurface) hint() string {
	switch {
	case !s.onSearch():
		return "enter/space toggle · → details · / search · t sort · esc close"
	case s.query() != "":
		return "type to filter · ↓/enter list · esc clear"
	}
	return "type to filter · ↓/enter list · esc close"
}

func (s *skillsSurface) view(width, maxHeight int) string {
	s.width, s.maxHeight = width, maxHeight
	if sk, ok := s.current(); ok && s.detail {
		return clampLines(s.detailView(sk, width, maxHeight), maxHeight)
	}
	rows := s.shown
	nameWidth := 0
	for _, sk := range rows {
		nameWidth = max(nameWidth, lipgloss.Width(sk.Name))
	}
	// The name column takes at most 40% of the width, so a long name leaves its facts room.
	nameWidth = min(nameWidth, width*2/5)
	chrome := searchPickerChrome{title: "Skills", titleSuffix: " · " + s.countText(len(rows)), placeholder: "Search skills…"}
	if s.byTokens {
		chrome.titleSuffix += " · sorted by tokens"
	}
	var b strings.Builder
	b.WriteString(searchPickerView(width, &s.picker, chrome, s.rowBudget(), s.emptyText(), func(itemIdx int, selected bool) string {
		return skillRow(rows[itemIdx], nameWidth, width, selected && !s.onSearch())
	}, nil))
	b.WriteString(s.footer(width))
	return strings.TrimSuffix(b.String(), "\n")
}

func (s *skillsSurface) countText(shown int) string {
	if s.query() != "" {
		return fmt.Sprintf("%d matching", shown)
	}
	skills, commands := 0, 0
	for _, sk := range s.status.Skills {
		if sk.Command {
			commands++
		} else {
			skills++
		}
	}
	if commands == 0 {
		return plural(skills, "skill")
	}
	return plural(skills, "skill") + ", " + plural(commands, "command")
}

func (s *skillsSurface) emptyText() string {
	if s.loadErr != nil {
		return warnStyle.Render("  Couldn't load skills: " + s.loadErr.Error())
	}
	if s.query() != "" {
		return dimStyle.Render(fmt.Sprintf("  No skills match %q", s.query()))
	}
	return dimStyle.Render("  No skills found. Add one under .agents/skills/ in this project or your home folder.")
}

// footer is the problems no listed skill owns, the last change's answer and the key hint.
func (s *skillsSurface) footer(width int) string {
	var b strings.Builder
	if problems := s.looseProblems(); len(problems) > 0 {
		b.WriteString("\n" + warnStyle.Render("  ⚠ "+plural(len(problems), "skill problem")) + "\n")
		for i, p := range problems {
			if i == maxSkillProblemLines {
				b.WriteString(dimStyle.Render(fmt.Sprintf("    and %d more", len(problems)-i)) + "\n")
				break
			}
			b.WriteString(dimStyle.Render(truncateLine("    "+p.Path+": "+p.Reason, width)) + "\n")
		}
	}
	b.WriteString(s.noteView(width))
	b.WriteString("\n" + dimStyle.Render("  "+s.hint()) + "\n")
	return b.String()
}

func (s *skillsSurface) noteView(width int) string {
	if s.note == "" {
		return ""
	}
	lines := strings.Split(wrapText(s.note, width-2), "\n")
	return "\n" + dimStyle.Render(indentLines(clipWrapped(lines, maxSkillNoteLines, width-2), "  ")) + "\n"
}

const (
	maxSkillProblemLines = 3
	maxSkillNoteLines    = 3
)

// looseProblems are the discovery problems outside every listed skill, such as a SKILL.md that didn't load.
func (s *skillsSurface) looseProblems() []serverapi.SkillProblem {
	var loose []serverapi.SkillProblem
	for _, p := range s.status.Problems {
		if !slices.ContainsFunc(s.status.Skills, func(sk SkillInfo) bool { return ownsProblem(sk, p) }) {
			loose = append(loose, p)
		}
	}
	return loose
}

func ownsProblem(sk SkillInfo, p serverapi.SkillProblem) bool {
	return !sk.Command && sk.Path != "" && (p.Path == sk.Path || strings.HasPrefix(p.Path, sk.Path+string(filepath.Separator)))
}

// rowBudget is the list's share of the height: the rule, title and search box take 6 lines, then the footer.
func (s *skillsSurface) rowBudget() int {
	return max(s.maxHeight-6-strings.Count(s.footer(s.width), "\n"), 3)
}

// detailView keeps the actions and the hint in place and scrolls what is above them.
func (s *skillsSurface) detailView(sk SkillInfo, width, maxHeight int) string {
	head := panelRule(width) + "\n\n" + boldStyle.Render("Skills") + dimStyle.Render(" › "+sk.Name) + "\n\n"
	actions := skillActions(sk)
	var tail strings.Builder
	if len(actions) > 0 {
		tail.WriteString("\n")
	}
	for i, action := range actions {
		if i == s.actionCursor {
			tail.WriteString(boldStyle.Render("> "+action) + "\n")
		} else {
			tail.WriteString("  " + action + "\n")
		}
	}
	if s.actionCursor >= 0 && s.actionCursor < len(actions) && actions[s.actionCursor] == "Trust" {
		// Trust outlives this session, so its risk shows before enter, not only in the answer after.
		tail.WriteString("\n" + warnStyle.Render(indentLines(wrapText(trustWarning, width-2), "  ")) + "\n")
	}
	tail.WriteString(s.noteView(width) + "\n")
	s.infoRows = maxHeight - strings.Count(head, "\n") - strings.Count(tail.String(), "\n") - 1
	info := s.info.window(s.skillInfo(sk, width), s.infoRows)
	hint := "← back"
	switch {
	case s.actionCursor >= 0:
		hint = "↑/↓ move · enter apply · ← back"
	case len(actions) > 0 || s.info.limit > 0:
		hint = "↑/↓ move · ← back"
	}
	return head + info + tail.String() + dimStyle.Render("  "+hint)
}

func (s *skillsSurface) skillInfo(sk SkillInfo, width int) string {
	var b strings.Builder
	usage := "/" + sk.Name
	if sk.ArgumentHint != "" {
		usage += " " + sk.ArgumentHint
	}
	b.WriteString(mcpField("Usage", usage))
	b.WriteString(mcpField("Status", skillStatusText(sk)))
	b.WriteString(mcpField("Source", dimStyle.Render(skillSourceLabel(sk))))
	b.WriteString(mcpField("Path", dimStyle.Render(cmp.Or(sk.Path, "built into pw"))))
	if len(sk.AllowedTools) > 0 {
		b.WriteString(mcpField("Allowed tools", dimStyle.Render(strings.Join(sk.AllowedTools, ", "))))
	}
	if sk.DynamicShell {
		b.WriteString(mcpField("Dynamic shell", dimStyle.Render("declared")))
	}
	if trust := skillTrustText(sk); trust != "" {
		b.WriteString(mcpField("Trust", trust))
	}
	if !sk.Command {
		b.WriteString(mcpField("Context", dimStyle.Render(skillTokens(sk.Tokens)+" tokens")))
	}
	for _, note := range skillNotes(sk) {
		b.WriteString(dimStyle.Render("  "+note) + "\n")
	}
	if sk.Description != "" {
		b.WriteString("\n" + indentLines(wrapText(sk.Description, width-4), "  ") + "\n")
	}
	var problems []string
	for _, p := range s.status.Problems {
		if ownsProblem(sk, p) {
			problems = append(problems, p.Path+": "+p.Reason)
		}
	}
	if len(problems) > 0 {
		b.WriteString("\n" + warnStyle.Render("  Problems") + "\n" + dimStyle.Render(indentLines(wrapText(strings.Join(problems, "\n"), width-4), "    ")) + "\n")
	}
	return b.String()
}

const trustWarning = "Its shell commands and allowed tools will run whenever it's used, and they can run any code. Only trust it if you trust where it came from."

func skillStatusText(sk SkillInfo) string {
	status := "on"
	if sk.Disabled {
		status = "off"
	}
	if sk.Active {
		status += " · in use this session"
	}
	return status
}

func skillTrustText(sk SkillInfo) string {
	switch sk.Trust {
	case serverapi.SkillTrustRequired:
		return warnStyle.Render("needed before its shell and allowed tools run")
	case serverapi.SkillTrustSaved:
		return "trusted, checked again on each use"
	case serverapi.SkillTrustImplicit:
		if sk.Source == "built-in" {
			return "trusted (built-in)"
		}
		return "trusted (personal)"
	}
	return ""
}

// skillNotes explain why a skill reaches fewer places than its settings say.
func skillNotes(sk SkillInfo) []string {
	var notes []string
	if sk.Reserved {
		notes = append(notes, "A built-in command has this name, so neither you nor the model can run it.")
	}
	switch {
	case sk.OverModelLimit && sk.UserInvocable:
		notes = append(notes, "Hidden from the model: more skills than its catalog holds. You can still run it.")
	case sk.OverModelLimit:
		notes = append(notes, "Hidden from the model: more skills than its catalog holds, and it has no /name, so nothing can run it.")
	}
	if sk.ShadowsCommand {
		notes = append(notes, "Hides the custom command /"+sk.Name+".")
	}
	for _, path := range sk.Shadowed {
		notes = append(notes, "Hides "+path+".")
	}
	return notes
}
