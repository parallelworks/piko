package tui

import (
	"context"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

type argumentQuery struct {
	prefix string // invocation up to the argument, without the slash
	text   string
}

func (c composer) argumentQuery() argumentQuery {
	value := c.textarea.Value()
	if !strings.HasPrefix(value, "/") || strings.ContainsAny(value, "\r\n\u2028\u2029") {
		return argumentQuery{}
	}
	i := strings.IndexAny(value, " \t")
	if i < 2 {
		return argumentQuery{}
	}
	name := value[1:i]
	args := strings.TrimLeft(value[i:], " \t")
	switch name {
	case "model", "effort", "allocation", "skills":
		if _, ok := c.knownCommand(name); !ok {
			return argumentQuery{}
		}
	default:
		return argumentQuery{}
	}
	if name == "skills" {
		if end := strings.IndexAny(args, " \t"); end >= 0 {
			if !skillTakesName(args[:end]) {
				return argumentQuery{}
			}
			name += " " + args[:end]
			args = args[end:]
		}
	}
	return argumentQuery{prefix: name, text: strings.TrimSpace(args)}
}

type argumentOption struct {
	value, label, description string
}

func (o argumentOption) matches(lower string, verb bool) bool {
	if verb {
		return strings.HasPrefix(o.value, lower)
	}
	return strings.Contains(strings.ToLower(o.value), lower) || strings.Contains(strings.ToLower(o.label), lower)
}

// One draft owns the requests. Edits to the same argument only filter its results.
type argumentCompletion struct {
	argumentQuery
	agent   AgentRunner
	client  *parallelworks.Client
	session string
	cancel  context.CancelFunc
	models  *modelPickerSurface
	noTools bool
	all     []argumentOption
	choices []SlashCommandInfo
	hint    string
	current string
}

type argumentOptionsMsg struct {
	from *argumentCompletion
	all  []argumentOption
	hint string
}

func (c *composer) closeArguments() {
	if a := c.arguments; a != nil {
		if a.models != nil {
			a.models.closed()
		}
		if a.cancel != nil {
			a.cancel()
		}
		c.arguments = nil
		c.palettePicker.resetTop()
	}
}

func (m *FSModel) refreshArguments() tea.Cmd {
	c := &m.composer
	q := c.argumentQuery()
	if q.prefix == "" || !m.composerActive() || !c.paletteEnabled() ||
		(q.prefix == "allocation" && !serverapi.IsOrgModel(m.agent.Model())) {
		c.closeArguments()
		return nil
	}
	a := c.arguments
	if a == nil || a.prefix != q.prefix || a.agent != m.agent || a.client != m.client || a.session != m.agent.SessionId() {
		c.closeArguments()
		a = &argumentCompletion{argumentQuery: q, agent: m.agent, client: m.client, session: m.agent.SessionId()}
		c.arguments = a
		cmd := a.start(m)
		c.palettePicker.resetTop()
		a.filter()
		return cmd
	}
	switch {
	case a.models != nil && a.noTools != m.agent.ToolsEffectivelyDisabled():
		a.modelOptions()
	case a.prefix == "effort" && a.current != m.agent.Effort():
		a.efforts()
	case a.text == q.text:
		return nil
	}
	if a.text != q.text {
		a.text = q.text
		c.palettePicker.resetTop()
	}
	m.refilterArguments()
	return nil
}

func (a *argumentCompletion) start(m *FSModel) tea.Cmd {
	switch a.prefix {
	case "model":
		return a.startModels(m)
	case "effort":
		a.efforts()
	case "skills":
		a.all = skillVerbs
		a.hint = "No matching actions"
	default:
		ctx, cancel := context.WithCancel(m.ctx)
		a.cancel = cancel
		if a.prefix == "allocation" {
			a.hint = "Loading allocations…"
			return func() tea.Msg {
				defer cancel()
				return a.allocations(ctx)
			}
		}
		a.hint = "Loading skills…"
		return func() tea.Msg {
			defer cancel()
			return a.skills(ctx)
		}
	}
	return nil
}

func (m *FSModel) landArgumentOptions(msg argumentOptionsMsg) {
	a := m.composer.arguments
	if a == nil || msg.from != a {
		return
	}
	a.all, a.hint = msg.all, msg.hint
	m.refilterArguments()
}

// Results arriving after navigation must not change which value Enter picks.
func (m *FSModel) refilterArguments() {
	a, p := m.composer.arguments, &m.composer.palettePicker
	var selected string
	if p.moved && p.cursor < len(a.choices) {
		selected = a.choices[p.cursor].Name
	}
	a.filter()
	p.resetTop()
	if selected != "" {
		if i := slices.IndexFunc(a.choices, func(cmd SlashCommandInfo) bool { return cmd.Name == selected }); i >= 0 {
			p.cursor, p.moved = i, true
			measurePalette(p, a.choices, m.width)
			p.setRows(len(a.choices), func(int) string { return "" })
			p.followCursor(maxPaletteRows)
		}
	}
}

func (a *argumentCompletion) filter() {
	query, exact := strings.ToLower(a.text), a.text
	if a.prefix == "model" && serverapi.IsClaudeModel(a.agent.Model()) && !strings.Contains(exact, "/") {
		exact = serverapi.ClaudeModelPrefix + exact
	}
	a.choices = nil
	for _, option := range a.all {
		if !option.matches(query, a.prefix == "skills") {
			continue
		}
		if option.value == "" || strings.TrimSpace(option.value) != option.value ||
			strings.ContainsAny(option.value, "\u2028\u2029") || sanitizeLabel(option.value) != option.value {
			continue
		}
		label := option.label
		if label == "" {
			label = option.value
		}
		choice := SlashCommandInfo{Name: a.prefix + " " + option.value, Usage: sanitizeLabel(label), Description: sanitizeLabel(option.description)}
		if option.value == exact {
			a.choices = slices.Insert(a.choices, 0, choice)
		} else {
			a.choices = append(a.choices, choice)
		}
	}
}

// Keep bare pickers and explicit names. In particular, a partial name must
// never silently change billing or grant trust to a different skill.
func (a *argumentCompletion) submitTyped() bool {
	if a.text == "" {
		return true
	}
	switch a.prefix {
	case "model":
		return strings.Contains(a.text, "/") || (serverapi.IsClaudeModel(a.agent.Model()) && !strings.ContainsAny(a.text, " \t"))
	case "effort", "skills":
		return false
	default:
		return true
	}
}

func (a *argumentCompletion) efforts() {
	a.current = a.agent.Effort()
	levels := EffortSliderLevels()
	current := effortIndex(a.current, levels)
	a.all = nil
	for i, level := range levels {
		option := argumentOption{value: level.Value}
		if i == current {
			option.description = "current"
		}
		a.all = append(a.all, option)
	}
	a.hint = "No matching effort levels"
}

func (a *argumentCompletion) allocations(ctx context.Context) argumentOptionsMsg {
	msg := argumentOptionsMsg{from: a, hint: "Could not load allocations. Open /allocation for details."}
	if a.client == nil {
		return msg
	}
	allocations, err := a.client.ListUserAllocations(ctx)
	if err != nil {
		return msg
	}
	msg.hint = "No allocations available"
	for _, alloc := range *allocations {
		// As in the shared client's model picker, only suggest allocations that can fund AI usage.
		if (alloc.NonChargeable != nil && *alloc.NonChargeable) || (alloc.Usable != nil && !*alloc.Usable) ||
			(len(alloc.Allowed) > 0 && !slices.Contains(alloc.Allowed, "ai")) {
			continue
		}
		msg.all = append(msg.all, argumentOption{value: alloc.Name, description: allocationUsage(alloc)})
		msg.hint = "No matching allocations"
	}
	return msg
}

var skillVerbs = []argumentOption{
	{value: "reload", description: "Refresh skills and commands"},
	{value: "enable", description: "Enable a disabled skill"},
	{value: "disable", description: "Hide a skill"},
	{value: "trust", description: "Allow tools and shell commands"},
	{value: "untrust", description: "Revoke saved trust"},
}

func skillTakesName(verb string) bool {
	return verb != "reload" && slices.ContainsFunc(skillVerbs, func(opt argumentOption) bool { return opt.value == verb })
}

func (a *argumentCompletion) skills(ctx context.Context) argumentOptionsMsg {
	msg := argumentOptionsMsg{from: a, hint: "Could not load skills. Open /skills for details."}
	status, err := a.agent.SkillsStatus(ctx)
	if err != nil {
		return msg
	}
	verb := strings.TrimPrefix(a.prefix, "skills ")
	msg.hint = "No skills to " + verb
	for _, skill := range status.Skills {
		if slices.ContainsFunc(skillActions(skill), func(action string) bool { return strings.EqualFold(action, verb) }) {
			msg.all = append(msg.all, argumentOption{value: skill.Name, description: skillSourceLabel(skill)})
			msg.hint = "No matching skills"
		}
	}
	return msg
}
