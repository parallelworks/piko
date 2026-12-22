package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/piko/serverapi"
)

// One draft owns the discovery requests. A different draft or session can't receive their replies.
type modelCompletion struct {
	picker  *modelPickerSurface
	session string
	query   string
	choices []SlashCommandInfo
}

func (c composer) modelQuery() (string, bool) {
	value := c.textarea.Value()
	afterModel := strings.HasPrefix(value, "/model ") || strings.HasPrefix(value, "/model\t")
	if !afterModel || strings.ContainsAny(value, "\r\n") {
		return "", false
	}
	if _, ok := c.knownCommand("model"); !ok {
		return "", false
	}
	return strings.TrimSpace(value[len("/model"):]), true
}

// Bare /model opens the picker. A qualified ID or Claude shorthand can be
// valid even before discovery finishes, or absent from the catalog entirely.
func (m FSModel) submitTypedModel() bool {
	query, model := m.composer.modelQuery()
	return model && (query == "" || strings.Contains(query, "/") ||
		(serverapi.IsClaudeModel(m.agent.Model()) && !strings.ContainsAny(query, " \t")))
}

func (m *FSModel) refreshModelCompletions() tea.Cmd {
	c := &m.composer
	query, typing := c.modelQuery()
	wanted := typing && m.composerActive() && c.paletteEnabled()
	p := c.modelCompletion.picker
	if p != nil && (!wanted || p.svc != m.agent || p.client != m.client || c.modelCompletion.session != m.agent.SessionId()) {
		p.closed()
		c.modelCompletion = modelCompletion{}
		p = nil
	}
	if !wanted {
		return nil
	}
	if p != nil {
		if query != c.modelCompletion.query {
			c.filterModels(query)
		}
		return nil
	}
	p = newModelPickerSurface(m.ctx, m.client, m.agent, sessionModel, false)
	c.modelCompletion = modelCompletion{picker: p, session: m.agent.SessionId()}
	var cmd tea.Cmd
	if p.unified() || hasSessionLocalModels(m.agent) || m.catalog.models == nil {
		cmd = p.loadCatalog(false, false)
	}
	// Show known platform choices while the combined picker reads each source.
	if m.catalog.models != nil && (p.unified() || !hasSessionLocalModels(m.agent)) {
		p.platformModels, p.issues = m.catalog.models, m.catalog.issues
		p.show(p.platformModels)
	}
	c.filterModels(query)
	return cmd
}

func (m *FSModel) landModelCompletions(msg pickerCatalogMsg) {
	c := &m.composer
	completion := &c.modelCompletion
	if completion.picker == nil || msg.from != completion.picker || msg.gen != completion.picker.gen {
		return
	}
	var selected string
	if c.palettePicker.moved && c.palettePicker.cursor < len(completion.choices) {
		selected = completion.choices[c.palettePicker.cursor].Name
	}
	completion.picker.landCatalog(msg)
	c.filterModels(completion.query)
	if selected != "" {
		if i := slices.IndexFunc(completion.choices, func(cmd SlashCommandInfo) bool { return cmd.Name == selected }); i >= 0 {
			c.palettePicker.cursor, c.palettePicker.moved = i, true
			measurePalette(&c.palettePicker, completion.choices, m.width)
			c.palettePicker.setRows(len(completion.choices), func(int) string { return "" })
			c.palettePicker.followCursor(maxPaletteRows)
		}
	}
}

func (c *composer) filterModels(query string) {
	p := c.modelCompletion.picker
	lower := strings.ToLower(query)
	noTools := p.svc.ToolsEffectivelyDisabled()
	exact := query
	if serverapi.IsClaudeModel(p.svc.Model()) && !strings.Contains(query, "/") {
		exact = serverapi.ClaudeModelPrefix + query
	}
	var choices []SlashCommandInfo
	for _, model := range p.all {
		if !modelMatches(model, lower) || p.issues.forModel(model) != nil || (model.ToolCallingMode == "none" && !noTools) {
			continue
		}
		if model.ID == "" || sanitizeLabel(model.ID) != model.ID {
			continue
		}
		choice := SlashCommandInfo{Name: "model " + model.ID, Usage: sanitizeLabel(modelDisplayName(model)), Description: model.ID}
		if model.ID == exact {
			choices = slices.Insert(choices, 0, choice)
		} else {
			choices = append(choices, choice)
		}
	}
	c.modelCompletion.query, c.modelCompletion.choices = query, choices
	c.palettePicker.resetTop()
}

func (c composer) modelCompletionHint() string {
	p := c.modelCompletion.picker
	switch {
	case p == nil:
		return ""
	case p.sources > 0:
		return "Loading models…"
	case len(p.all) == 0:
		return "No models available. Open /model for details."
	default:
		return "No matching models"
	}
}
