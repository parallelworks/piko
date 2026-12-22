package tui

import tea "charm.land/bubbletea/v2"

func (a *argumentCompletion) startModels(m *FSModel) tea.Cmd {
	p := newModelPickerSurface(m.ctx, m.client, m.agent, sessionModel, false)
	a.models = p
	var cmd tea.Cmd
	if p.unified() || hasSessionLocalModels(m.agent) || m.catalog.models == nil {
		cmd = p.loadCatalog(false, false)
	}
	// Show known platform choices while the combined picker reads each source.
	if m.catalog.models != nil && (p.unified() || !hasSessionLocalModels(m.agent)) {
		p.platformModels, p.issues = m.catalog.models, m.catalog.issues
		p.show(p.platformModels)
	}
	a.modelOptions()
	return cmd
}

func (m *FSModel) landModelCompletions(msg pickerCatalogMsg) {
	a := m.composer.arguments
	if a == nil || a.models == nil || msg.from != a.models || msg.gen != a.models.gen {
		return
	}
	a.models.landCatalog(msg)
	a.modelOptions()
	m.refilterArguments()
}

func (a *argumentCompletion) modelOptions() {
	p := a.models
	switch {
	case p.sources > 0:
		a.hint = "Loading models…"
	case len(p.all) == 0:
		a.hint = "No models available. Open /model for details."
	default:
		a.hint = "No matching models"
	}
	a.noTools = p.svc.ToolsEffectivelyDisabled()
	a.all = nil
	for _, model := range p.all {
		if p.issues.forModel(model) != nil || (model.ToolCallingMode == "none" && !a.noTools) {
			continue
		}
		a.all = append(a.all, argumentOption{value: model.ID, label: modelDisplayName(model), description: model.ID})
	}
}
