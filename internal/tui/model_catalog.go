package tui

import (
	"context"
	"errors"
	"slices"

	tea "charm.land/bubbletea/v2"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

type unifiedModelPicker interface{ UsesUnifiedModelPicker() bool }
type endpointModelProvider interface {
	EndpointModels(context.Context, bool) ([]parallelworks.ModelEntry, error)
}
type pickerCatalogMsg struct {
	from     *modelPickerSurface
	gen      int
	claude   bool
	endpoint bool
	models   []parallelworks.ModelEntry
	issues   []parallelworks.ProviderIssue
	err      error
}

func (p *modelPickerSurface) unified() bool {
	svc, ok := p.svc.(unifiedModelPicker)
	return ok && svc.UsesUnifiedModelPicker()
}
func (p *modelPickerSurface) closed() {
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
}
func (p *modelPickerSurface) fetchCombined(refresh bool) tea.Cmd {
	return p.fetch.start(p.loadCatalog(true, refresh))
}

// Inline suggestions use cached discovery and don't start a panel spinner.
func (p *modelPickerSurface) loadCatalog(refreshClaude, refreshEndpoints bool) tea.Cmd {
	p.closed()
	ctx, cancel := context.WithCancel(p.ctx)
	p.cancel = cancel
	p.gen++
	gen := p.gen
	p.platformModels = nil
	p.claudeModels = nil
	p.endpointModels = nil
	p.issues = nil
	p.notes = nil
	p.all = nil
	p.models = nil
	p.picker = newPickerWithSearch(0)
	p.want = p.currentModel()
	var commands []tea.Cmd
	if p.unified() || !hasSessionLocalModels(p.svc) {
		commands = append(commands, func() tea.Msg {
			msg := pickerCatalogMsg{from: p, gen: gen}
			if p.client == nil || p.client.PlatformHost() == "" {
				msg.err = errors.New("ACTIVATE is not configured on this host")
				return msg
			}
			response, err := p.client.ListAiChatModels(ctx)
			msg.err = err
			if err == nil {
				msg.models = response.Data
				msg.issues = response.ProviderIssues
			}
			return msg
		})
	}
	if svc, ok := p.svc.(localModelProvider); ok && p.target == sessionModel && (p.unified() || svc.HasLocalModels()) {
		commands = append(commands, func() tea.Msg {
			models, err := svc.LocalModels(ctx, refreshClaude)
			return pickerCatalogMsg{from: p, gen: gen, claude: true, models: models, err: err}
		})
	}
	if svc, ok := p.svc.(endpointModelProvider); ok && p.unified() {
		commands = append(commands, func() tea.Msg {
			models, err := svc.EndpointModels(ctx, refreshEndpoints)
			return pickerCatalogMsg{from: p, gen: gen, endpoint: true, models: models, err: err}
		})
	}
	p.sources = len(commands)
	return tea.Batch(commands...)
}
func (p *modelPickerSurface) landCatalog(msg pickerCatalogMsg) {
	if msg.from != p || msg.gen != p.gen {
		return
	}
	selected := p.want
	if selected == "" && p.cursor >= 0 && p.cursor < len(p.models) {
		selected = p.models[p.cursor].ID
	}
	p.sources--
	if msg.err != nil {
		label := "Platform models"
		if msg.claude {
			label = "Claude models — use /claude-code to set up"
		}
		if msg.endpoint {
			label = "Inference servers — configurations are saved locally on the session host; configure there with pw piko inference-servers"
		}
		p.notes = append(p.notes, label+": "+sanitizeLabel(msg.err.Error()))
	}
	if msg.endpoint {
		p.endpointModels = msg.models
	} else if msg.claude {
		p.claudeModels = msg.models
	} else {
		p.platformModels = msg.models
		p.issues = newProviderIssueSet(msg.issues)
	}
	p.all = sortModelsByProvider(slices.Concat(p.platformModels, p.claudeModels, p.endpointModels))
	p.refilter()
	p.selectModel(selected)
	p.fetch.pending = len(p.all) == 0 && p.sources > 0
	if p.sources == 0 {
		p.closed()
	}
}
