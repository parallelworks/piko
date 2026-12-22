package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
)

// modelTarget is what a model pick sets.
type modelTarget int

const (
	sessionModel  modelTarget = iota
	subagentModel             // the default for delegated tasks, set from /settings
)

// modelCatalog is the fetched model list the root shares with the pickers it opens; models is nil until one lands.
type modelCatalog struct {
	models []parallelworks.ModelEntry
	issues providerIssueSet
}

type localModelsLoadedMsg struct{ models []parallelworks.ModelEntry }

type localModelProvider interface {
	HasLocalModels() bool
	LocalModels(context.Context, bool) ([]parallelworks.ModelEntry, error)
}

func hasSessionLocalModels(svc any) bool {
	provider, ok := svc.(localModelProvider)
	return ok && provider.HasLocalModels()
}

// loadLocalModelNamesCmd loads the catalog the session state names its model from; a failure waits for /model to report it.
func loadLocalModelNamesCmd(ctx context.Context, provider localModelProvider) tea.Cmd {
	return func() tea.Msg {
		_, _ = provider.LocalModels(ctx, false)
		return nil
	}
}

// modelPickerSurface is the /model picker, which shows a spinner until its list arrives.
type modelPickerSurface struct {
	picker
	ctx                          context.Context
	client                       *parallelworks.Client
	svc                          ModelService
	target                       modelTarget
	clicks                       bool // clicks are captured, so the hint offers them
	fetch                        listFetch
	all                          []parallelworks.ModelEntry
	models                       []parallelworks.ModelEntry // all, filtered by the query
	cancel                       context.CancelFunc
	gen                          int
	sources                      int
	notes                        []string
	platformModels, claudeModels []parallelworks.ModelEntry
	endpointModels               []parallelworks.ModelEntry
	antigravityModels            []parallelworks.ModelEntry
	issues                       providerIssueSet // connections that cannot serve their models
	// want is the model the cursor lands on as the catalogs arrive, until the user moves it.
	want      string
	hintRows  int
	maxHeight int // from the last render, which keys measure against
}

func newModelPickerSurface(ctx context.Context, client *parallelworks.Client, svc ModelService, target modelTarget, clicks bool) *modelPickerSurface {
	return &modelPickerSurface{
		picker: newPickerWithSearch(0),
		ctx:    ctx,
		client: client,
		svc:    svc,
		target: target,
		clicks: clicks,
		fetch:  newListFetch("Fetching models..."),
	}
}

func (*modelPickerSurface) id() string { return "model" }

func (p *modelPickerSurface) loading() bool { return p.fetch.loading() }

// refresh fetches the list again, and is how a picker opened without the catalog loads.
func (p *modelPickerSurface) refresh() tea.Cmd {
	if p.unified() {
		return p.fetchCombined(true)
	}
	if hasSessionLocalModels(p.svc) {
		return p.fetchLocal(true)
	}
	return p.fetch.start(fetchModelsCmd(p.ctx, p.client))
}

// start opens on the catalog when it has a list, and fetches one when not.
func (p *modelPickerSurface) start(c *modelCatalog) tea.Cmd {
	if p.unified() {
		return p.fetchCombined(false)
	}
	if hasSessionLocalModels(p.svc) {
		return p.fetchLocal(false)
	}
	if c.models != nil {
		p.issues = c.issues
		p.show(c.models)
		return nil
	}
	return p.refresh()
}

func (p *modelPickerSurface) fetchLocal(refresh bool) tea.Cmd {
	return p.fetch.start(func() tea.Msg {
		models, err := p.svc.(localModelProvider).LocalModels(p.ctx, refresh)
		if err != nil {
			return modelsErrMsg{Err: err}
		}
		return localModelsLoadedMsg{models: models}
	})
}

func (p *modelPickerSurface) show(models []parallelworks.ModelEntry) {
	p.fetch.pending = false
	p.picker = newPickerWithSearch(0)
	p.all = sortModelsByProvider(models)
	p.refilter()
	p.selectModel(p.currentModel())
}

// currentModel is the model the target is set to now.
func (p *modelPickerSurface) currentModel() string {
	if p.target == subagentModel {
		return p.svc.SubagentModel()
	}
	return p.svc.Model()
}

// selectModel puts the cursor on the model when the list shows it.
func (p *modelPickerSurface) selectModel(id string) {
	if id == "" {
		return
	}
	if i := slices.IndexFunc(p.models, func(m parallelworks.ModelEntry) bool { return m.ID == id }); i >= 0 {
		p.cursor = i
	}
}

func (p *modelPickerSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case pickerCatalogMsg:
		p.landCatalog(msg)
	case tea.KeyPressMsg:
		return p.handleKey(msg)
	case spinner.TickMsg:
		return surfaceResult{}, p.fetch.tick(msg)
	case modelsLoadedMsg:
		if p.fetch.pending {
			p.issues = newProviderIssueSet(msg.Issues)
			p.show(msg.Models)
		}
	case localModelsLoadedMsg:
		if p.fetch.pending {
			p.show(msg.models)
		}
	case modelsErrMsg:
		// The root reports the error.
		if p.fetch.pending {
			return surfaceResult{close: true}, nil
		}
	}
	return surfaceResult{}, nil
}

func (p *modelPickerSurface) handleKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	if p.fetch.pending {
		if p.unified() && key.Matches(msg, pickerKeys.dismiss) {
			return surfaceResult{close: true}, nil
		}
		return surfaceResult{}, nil
	}
	p.want = ""
	if key.Matches(msg, modelPickerKeys.refresh) {
		return surfaceResult{}, p.refresh()
	}
	switch p.navigate(msg, pickerNav{budget: p.rowBudget()}) {
	case pickerRefilter:
		p.refilter()
	case pickerActivate:
		return p.pick()
	case pickerDismiss:
		return surfaceResult{close: true}, nil
	}
	return surfaceResult{}, nil
}

// pick sets the highlighted model; an org model with no allocation hands over to the allocation picker.
func (p *modelPickerSurface) pick() (surfaceResult, tea.Cmd) {
	if p.cursor < 0 || p.cursor >= len(p.models) {
		return surfaceResult{}, nil
	}
	selected := p.models[p.cursor]
	if issue := p.issues.forModel(selected); issue != nil {
		return surfaceResult{intent: noticeMsg{text: "This model is unavailable: " + providerIssueSummary(*issue) + ". Fix the connection's credentials or endpoint, then press ctrl+r to refresh.", style: warnStyle}}, nil
	}
	if selected.ToolCallingMode == "none" && !p.svc.ToolsEffectivelyDisabled() {
		return surfaceResult{intent: noticeMsg{text: "This model does not support tools. Relaunch " + host.Current().PikoCommand() + " with --no-tools to use it in chat-only mode, or use /model to pick a different model.", style: errorStyle}}, nil
	}
	if p.target == subagentModel {
		// Leaves the session's model alone and skips the allocation prompt: children inherit it.
		p.svc.SetSubagentModel(selected.ID)
		return surfaceResult{close: true}, nil
	}
	p.svc.SetModel(selected.ID)
	p.svc.SaveModelPreference(selected.ID)
	res := surfaceResult{close: true}
	if serverapi.IsOrgModel(selected.ID) && p.svc.Allocation() == "" {
		a := newAllocationPickerSurface(p.ctx, p.client, p.svc)
		res.push = a
		return res, a.refresh()
	}
	return res, nil
}

func (p *modelPickerSurface) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	if p.fetch.pending {
		return surfaceResult{}, nil, false
	}
	cursor, scroll := p.cursor, p.scroll
	clicked, took := p.listMouse(msg, row, searchPickerFirstRow(), p.rowBudget())
	if p.cursor != cursor || p.scroll != scroll {
		p.want = ""
	}
	if clicked {
		res, cmd := p.pick()
		return res, cmd, true
	}
	return surfaceResult{}, nil, took
}

func modelMatches(model parallelworks.ModelEntry, lower string) bool {
	return strings.Contains(strings.ToLower(model.ID), lower) ||
		model.Name != nil && strings.Contains(strings.ToLower(*model.Name), lower)
}

func (p *modelPickerSurface) refilter() {
	if p.query() == "" {
		p.models = p.all
	} else {
		lower := strings.ToLower(p.query())
		filtered := make([]parallelworks.ModelEntry, 0)
		for _, model := range p.all {
			if modelMatches(model, lower) {
				filtered = append(filtered, model)
			}
		}
		p.models = filtered
	}
	p.setRows(len(p.models), func(i int) string { return providerLabel(p.models[i]) })
}

// rowBudget caps the list so the transcript above keeps some space.
func (p *modelPickerSurface) rowBudget() int {
	return pickerRowBudget(p.maxHeight, 3+max(p.hintRows-1, 0))
}

func (p *modelPickerSurface) view(width, maxHeight int) string {
	p.maxHeight = maxHeight
	if p.fetch.pending {
		return p.fetch.view()
	}
	empty := dimStyle.Render("No models available")
	if p.query() != "" {
		empty = dimStyle.Render(fmt.Sprintf("No models match %q", p.query()))
	}
	hint := modelHint(p.clicks)
	if p.unified() {
		hint = "↑/↓ move · enter select · ctrl+r refresh · esc close"
	}
	if p.sources > 0 {
		hint = "Loading remaining models…\n" + hint
	}
	if len(p.notes) > 0 {
		for _, note := range p.notes {
			hint = truncateLine(note, width) + "\n" + hint
		}
	}
	if p.unified() {
		hint = wrapPanelText(hint, width, 0)
		p.hintRows = strings.Count(hint, "\n") + 1
	}
	chrome := searchPickerChrome{
		title:       "Select a model",
		titleSuffix: fmt.Sprintf("  %d models · %d providers", len(p.models), countProviders(p.rows)),
		placeholder: "Search models…",
		hint:        hint,
	}
	// The list can land with the cursor below the window, before a render has measured it.
	p.followCursor(p.rowBudget())
	noTools := p.svc.ToolsEffectivelyDisabled()
	return strings.TrimSuffix(searchPickerView(width, &p.picker, chrome, p.rowBudget(), empty, func(itemIdx int, selected bool) string {
		model := p.models[itemIdx]
		return renderModelItem(model, selected && !p.onSearch(), noTools, p.issues.forModel(model) != nil)
	}, func(h string) string {
		header := groupHeadingStyle.Render("  " + h)
		if issue := p.issueForLabel(h); issue != nil {
			header += warnStyle.Render("  ⚠ " + providerIssueSummary(*issue))
		}
		return header
	}), "\n")
}

// issueForLabel returns a group heading's problem, matched through the models under it.
// Labels are display names, which can collide across connections, so every model under
// the label is checked rather than only the first.
func (p *modelPickerSurface) issueForLabel(label string) *parallelworks.ProviderIssue {
	for _, model := range p.models {
		if providerLabel(model) != label {
			continue
		}
		if issue := p.issues.forModel(model); issue != nil {
			return issue
		}
	}
	return nil
}

// modelHint advertises mouse interactions only while clicks are actually captured.
func modelHint(mouse bool) string {
	if mouse {
		return "type to filter · ↑/↓ or scroll move · click or enter select · ctrl+r refresh · esc close"
	}
	return "type to filter · ↑/↓ move · enter select · ctrl+r refresh · esc close"
}

func modelDisplayName(model parallelworks.ModelEntry) string {
	if model.Name != nil && *model.Name != "" && *model.Name != model.ID {
		return *model.Name
	}
	return modelShortName(model)
}

// renderModelItem shows the friendly name, the full ID dimmed so the exact identifier stays visible, and what the model can't do.
func renderModelItem(model parallelworks.ModelEntry, selected, noTools, unavailable bool) string {
	name := modelDisplayName(model)
	id := dimStyle.Render("  " + model.ID)
	if unavailable {
		// The pinned header carries the reason; the row only reads as unpickable.
		if !selected {
			return pickerNoPointer + dimStyle.Render(name) + id
		}
		return dimStyle.Render(pickerPointer+name) + id
	}
	capability := ""
	switch model.ToolCallingMode {
	case "emulated":
		if noTools {
			capability = dimStyle.Render("  no tools")
		} else {
			capability = dimStyle.Render("  emulated tools")
		}
	case "none":
		if noTools {
			capability = dimStyle.Render("  no tools")
		} else {
			capability = errorStyle.Render("  unavailable · use --no-tools")
		}
	}
	if model.SupportsVision != nil && !*model.SupportsVision {
		capability += dimStyle.Render("  text only")
	}
	// Nothing checked that the provider serves a name its owner typed in.
	if model.Manual != nil && *model.Manual {
		capability += dimStyle.Render("  added by name")
	}
	return listRow(name, selected) + id + capability
}

// sortModelsByProvider makes each provider's models contiguous, in first-appearance order: rows group by adjacency.
func sortModelsByProvider(models []parallelworks.ModelEntry) []parallelworks.ModelEntry {
	rank := make(map[string]int, len(models))
	for _, model := range models {
		p := providerLabel(model)
		if _, ok := rank[p]; !ok {
			rank[p] = len(rank)
		}
	}
	sorted := slices.Clone(models)
	slices.SortStableFunc(sorted, func(a, b parallelworks.ModelEntry) int {
		return rank[providerLabel(a)] - rank[providerLabel(b)]
	})
	return sorted
}

// providerLabel is a model's group heading: its Provider, then OwnedBy, then "Other".
func providerLabel(model parallelworks.ModelEntry) string {
	if model.Provider != nil && *model.Provider != "" {
		return *model.Provider
	}
	if model.OwnedBy != "" {
		return model.OwnedBy
	}
	return "Other"
}

// modelShortName is the model ID after its last "/", shown under a provider header.
func modelShortName(model parallelworks.ModelEntry) string {
	if i := strings.LastIndex(model.ID, "/"); i >= 0 && i < len(model.ID)-1 {
		return model.ID[i+1:]
	}
	return model.ID
}
