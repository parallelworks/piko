package tui

import (
	"context"
	"errors"
	"slices"

	tea "charm.land/bubbletea/v2"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

type unifiedModelPicker interface{ UsesUnifiedModelPicker() bool }
type pickerCatalogMsg struct {
	from   *modelPickerSurface
	gen    int
	claude bool
	models []parallelworks.ModelEntry
	err    error
}

func (p *modelPickerSurface) unified() bool {
	svc, ok := p.svc.(unifiedModelPicker)
	return ok && svc.UsesUnifiedModelPicker() && p.target == sessionModel
}
func (p *modelPickerSurface) closed() {
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
}
func (p *modelPickerSurface) fetchCombined() tea.Cmd {
	p.closed()
	ctx, cancel := context.WithCancel(p.ctx)
	p.cancel = cancel
	p.gen++
	gen := p.gen
	p.sources = 2
	p.platformModels = nil
	p.claudeModels = nil
	p.notes = nil
	p.all = nil
	p.models = nil
	p.picker = newPickerWithSearch(0)
	return p.fetch.start(tea.Batch(func() tea.Msg {
		msg := pickerCatalogMsg{from: p, gen: gen}
		if p.client == nil {
			msg.err = errors.New("platform connection is unavailable")
			return msg
		}
		response, err := p.client.ListAiChatModels(ctx)
		msg.err = err
		if err == nil {
			msg.models = response.Data
		}
		return msg
	}, func() tea.Msg {
		models, err := p.svc.(localModelProvider).LocalModels(ctx, true)
		return pickerCatalogMsg{from: p, gen: gen, claude: true, models: models, err: err}
	}))
}
func (p *modelPickerSurface) landCatalog(msg pickerCatalogMsg) {
	if msg.from != p || msg.gen != p.gen {
		return
	}
	selected := ""
	if p.cursor >= 0 && p.cursor < len(p.models) {
		selected = p.models[p.cursor].ID
	}
	p.sources--
	if msg.err != nil {
		label := "Platform models"
		if msg.claude {
			label = "Claude models — use /claude-code to set up"
		}
		p.notes = append(p.notes, label+": "+sanitizeLabel(msg.err.Error()))
	}
	if msg.claude {
		p.claudeModels = msg.models
	} else {
		p.platformModels = msg.models
	}
	p.all = sortModelsByProvider(append(append([]parallelworks.ModelEntry{}, p.platformModels...), p.claudeModels...))
	p.refilter()
	if selected != "" {
		if i := slices.IndexFunc(p.models, func(m parallelworks.ModelEntry) bool { return m.ID == selected }); i >= 0 {
			p.cursor = i
		}
	}
	p.fetch.pending = len(p.all) == 0 && p.sources > 0
	if p.sources == 0 {
		p.closed()
	}
}
