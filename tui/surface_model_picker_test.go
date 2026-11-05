package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

type localModelService struct {
	stubModels
	refresh []bool
}

func (*localModelService) HasLocalModels() bool { return true }

func (s *localModelService) LocalModels(_ context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	s.refresh = append(s.refresh, refresh)
	return []parallelworks.ModelEntry{{ID: "claude-code/sonnet", Name: new("Sonnet 5.5")}}, nil
}

func TestModelPickerUsesSessionLocalCatalog(t *testing.T) {
	svc := &localModelService{}
	p := newModelPickerSurface(t.Context(), nil, svc, sessionModel, false)
	cmd := p.start(&modelCatalog{models: []parallelworks.ModelEntry{{ID: "owner:provider/model"}}})
	if cmd == nil || !p.loading() {
		t.Fatal("local catalog did not load asynchronously")
	}
	for _, fetch := range cmd().(tea.BatchMsg) {
		p.update(fetch())
	}
	if len(p.models) != 1 || p.models[0].ID != "claude-code/sonnet" {
		t.Fatalf("models=%v", p.models)
	}
	if view := ansi.Strip(p.view(80, 20)); !strings.Contains(view, "Sonnet 5.5") {
		t.Fatalf("runtime model name is missing from the picker: %s", view)
	}
	execCmds(p.refresh())
	if len(svc.refresh) != 2 || svc.refresh[0] || !svc.refresh[1] {
		t.Fatalf("initial load and refresh flags=%v", svc.refresh)
	}
	p.update(localModelsLoadedMsg{models: []parallelworks.ModelEntry{{ID: "claude-code/opus"}}})
	if p.loading() || p.models[0].ID != "claude-code/opus" {
		t.Fatalf("models=%v loading=%v", p.models, p.loading())
	}
}

type localModelsAgent struct {
	*stubAgent
	loads []bool
}

func (*localModelsAgent) HasLocalModels() bool { return true }

func (a *localModelsAgent) LocalModels(_ context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	a.loads = append(a.loads, refresh)
	return nil, nil
}

func TestFSStartupLoadsTheLocalCatalogThatNamesTheModel(t *testing.T) {
	agent := &localModelsAgent{stubAgent: &stubAgent{model: "claude-code/opus"}}
	collectCmdMsgs(NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}).Init())
	if !slices.Equal(agent.loads, []bool{false}) {
		t.Fatalf("catalog loads = %v, want one cached load at startup", agent.loads)
	}
}

// loadedModelPicker shows models at the size a 24-row terminal gives the picker.
func loadedModelPicker(t *testing.T, svc *stubModels, target modelTarget, models ...parallelworks.ModelEntry) *modelPickerSurface {
	t.Helper()
	p := newModelPickerSurface(t.Context(), nil, svc, target, true)
	p.show(models)
	var h surfaceHost
	p.view(80, h.budget(24))
	return p
}

func TestModelPickerLoadsInPlace(t *testing.T) {
	p := newModelPickerSurface(t.Context(), nil, &stubModels{}, sessionModel, true)
	if cmd := p.refresh(); cmd == nil {
		t.Fatal("refresh returned no fetch")
	}
	if !p.loading() {
		t.Error("the picker is not loading")
	}
	if view := p.view(80, 17); !strings.Contains(view, "Fetching models...") {
		t.Errorf("a loading picker should show its spinner line, got %q", view)
	}
	// Keys and the mouse wait for the list.
	if res, cmd := p.update(tea.KeyPressMsg{Code: tea.KeyEscape}); res.close || cmd != nil {
		t.Error("esc acted on a loading picker")
	}
	if _, _, took := p.mouse(tea.MouseWheelMsg{Button: tea.MouseWheelDown}, searchPickerFirstRow()); took {
		t.Error("a loading picker took the wheel from the transcript")
	}

	p.update(modelsLoadedMsg{Models: []parallelworks.ModelEntry{{ID: "org:OpenAI/gpt-5"}}})
	if p.loading() || len(p.models) != 1 {
		t.Fatalf("the list did not replace the spinner: loading %v, %d models", p.loading(), len(p.models))
	}
	if view := p.view(80, 17); !strings.Contains(view, "Select a model") {
		t.Errorf("a loaded picker should show its list, got %q", view)
	}
}

func TestModelPickerSpinnerStopsWithTheList(t *testing.T) {
	p := newModelPickerSurface(t.Context(), nil, &stubModels{}, sessionModel, true)
	p.refresh()
	before := p.view(80, 17)
	if _, cmd := p.update(p.fetch.spinner.Tick()); cmd == nil {
		t.Fatal("the spinner stopped while the list loads")
	}
	if p.view(80, 17) == before {
		t.Error("the spinner did not advance")
	}
	p.update(modelsLoadedMsg{Models: []parallelworks.ModelEntry{{ID: "org:OpenAI/gpt-5"}}})
	if _, cmd := p.update(p.fetch.spinner.Tick()); cmd != nil {
		t.Error("the spinner kept ticking after the list landed")
	}
}

func TestModelPickerClosesOnAFetchError(t *testing.T) {
	p := newModelPickerSurface(t.Context(), nil, &stubModels{}, sessionModel, true)
	p.refresh()
	if res, _ := p.update(modelsErrMsg{Err: errors.New("unreachable")}); !res.close {
		t.Error("a failed fetch left the picker open")
	}
}

func TestModelPickerCtrlRRefetches(t *testing.T) {
	p := loadedModelPicker(t, &stubModels{}, sessionModel,
		parallelworks.ModelEntry{ID: "org:OpenAI/gpt-5"}, parallelworks.ModelEntry{ID: "org:OpenAI/gpt-5-codex"})
	for _, r := range "codex" {
		p.update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, cmd := p.update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	if cmd == nil || !p.loading() {
		t.Fatalf("ctrl+r should refetch: loading %v", p.loading())
	}
	// The fresh list opens unfiltered, at the top.
	p.update(modelsLoadedMsg{Models: []parallelworks.ModelEntry{{ID: "org:OpenAI/gpt-5"}, {ID: "org:OpenAI/gpt-5-codex"}}})
	if p.query() != "" || p.cursor != 0 || len(p.models) != 2 {
		t.Errorf("refetched list kept query %q, cursor %d, %d models; want a fresh list", p.query(), p.cursor, len(p.models))
	}
}

func TestModelPickerSetsTheSessionModel(t *testing.T) {
	svc := &stubModels{}
	p := loadedModelPicker(t, svc, sessionModel, parallelworks.ModelEntry{ID: "me:openai/gpt-5"})
	res, _ := p.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if svc.model != "me:openai/gpt-5" || svc.savedModel != "me:openai/gpt-5" {
		t.Errorf("model %q, saved %q; want both the picked model", svc.model, svc.savedModel)
	}
	if !res.close || res.push != nil {
		t.Errorf("result %+v, want the picker closed with nothing after it", res)
	}
	if n, ok := res.intent.(settingMsg); !ok || n.text != "Model: me:openai/gpt-5" {
		t.Errorf("intent = %#v, want the model notice", res.intent)
	}
}

func TestModelPickerNoticeNamesAClaudeModel(t *testing.T) {
	model := parallelworks.ModelEntry{ID: "claude-code/default", Name: new("Default (recommended)")}
	names := map[string]string{model.ID: "Opus 5.5"}
	res, _ := loadedModelPicker(t, &stubModels{names: names}, sessionModel, model).update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if n, ok := res.intent.(settingMsg); !ok || n.text != "Model: Opus 5.5" {
		t.Errorf("intent = %#v, want the model's name in the notice", res.intent)
	}
	res, _ = loadedModelPicker(t, &stubModels{names: names}, subagentModel, model).update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if n, ok := res.intent.(noticeMsg); !ok || n.text != "Subagent model: Opus 5.5" {
		t.Errorf("intent = %#v, want the model's name in the subagent notice", res.intent)
	}
}

func TestModelPickerSubagentTargetSetsTheDefaultOnly(t *testing.T) {
	svc := &stubModels{}
	p := loadedModelPicker(t, svc, subagentModel, parallelworks.ModelEntry{ID: "org:OpenAI/cheap"})
	res, _ := p.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if svc.subagentModel != "org:OpenAI/cheap" {
		t.Errorf("subagent default = %q, want the picked model", svc.subagentModel)
	}
	if svc.model != "" || svc.savedModel != "" {
		t.Errorf("session model changed to %q (saved %q); the subagent target must not touch it", svc.model, svc.savedModel)
	}
	// Children inherit the session's allocation, so an org model asks for none.
	if !res.close || res.push != nil {
		t.Errorf("result %+v, want the picker closed with nothing after it", res)
	}
	if n, ok := res.intent.(noticeMsg); !ok || n.text != "Subagent model: org:OpenAI/cheap" {
		t.Errorf("intent = %#v, want the subagent model notice", res.intent)
	}
}

func TestModelPickerRefusesAToolLessModelWithToolsOn(t *testing.T) {
	model := parallelworks.ModelEntry{ID: "org:Text/model", ToolCallingMode: "none"}
	svc := &stubModels{}
	p := loadedModelPicker(t, svc, sessionModel, model)
	res, _ := p.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if svc.model != "" || res.close {
		t.Fatalf("unsupported model %q was selected in agentic mode", svc.model)
	}
	if n, ok := res.intent.(noticeMsg); !ok || !strings.Contains(n.text, "--no-tools") {
		t.Errorf("intent = %#v, want the --no-tools notice", res.intent)
	}

	chatOnly := &stubModels{noTools: true}
	p = loadedModelPicker(t, chatOnly, sessionModel, model)
	p.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if chatOnly.model != model.ID {
		t.Errorf("chat-only mode selected %q, want %q", chatOnly.model, model.ID)
	}
}

func TestModelPickerHandsAnOrgModelToTheAllocationPicker(t *testing.T) {
	org := parallelworks.ModelEntry{ID: "org:OpenAI/gpt-5"}
	p := loadedModelPicker(t, &stubModels{}, sessionModel, org)
	res, cmd := p.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	a, ok := res.push.(*allocationPickerSurface)
	if !res.close || !ok {
		t.Fatalf("result %+v, want the allocation picker in the model picker's place", res)
	}
	if cmd == nil || !a.loading() {
		t.Errorf("the allocation picker should be fetching: loading %v", a.loading())
	}
	if n, ok := res.intent.(settingMsg); !ok || n.text != "Model: org:OpenAI/gpt-5" {
		t.Errorf("intent = %#v, want the model notice", res.intent)
	}

	p = loadedModelPicker(t, &stubModels{allocation: "prod"}, sessionModel, org)
	if res, _ := p.update(tea.KeyPressMsg{Code: tea.KeyEnter}); res.push != nil {
		t.Error("an allocation is already set, so no allocation picker should follow")
	}
}

func TestModelPickerOpensOnTheCurrentModel(t *testing.T) {
	models := make([]parallelworks.ModelEntry, 30)
	for i := range models {
		models[i] = parallelworks.ModelEntry{ID: fmt.Sprintf("model-%d", i)}
	}
	p := loadedModelPicker(t, &stubModels{model: "model-25", subagentModel: "model-3"}, sessionModel, models...)
	if p.cursor != 25 {
		t.Fatalf("cursor = %d, want 25 (the session's model)", p.cursor)
	}
	if view := ansi.Strip(p.view(80, 17)); !strings.Contains(view, pickerPointer+"model-25") {
		t.Errorf("the current model is not on screen:\n%s", view)
	}
	p = loadedModelPicker(t, &stubModels{model: "model-25", subagentModel: "model-3"}, subagentModel, models...)
	if p.cursor != 3 {
		t.Errorf("cursor = %d, want 3 (the subagent model)", p.cursor)
	}
	p = loadedModelPicker(t, &stubModels{model: "gone"}, sessionModel, models...)
	if p.cursor != 0 {
		t.Errorf("cursor = %d, want the top when the current model is not listed", p.cursor)
	}
}

func TestCombinedPickerLandsOnTheCurrentModelWhenItsCatalogArrives(t *testing.T) {
	platform := pickerCatalogMsg{gen: 1, models: []parallelworks.ModelEntry{{ID: "o:p/a"}, {ID: "o:p/b"}}}
	claude := pickerCatalogMsg{gen: 1, claude: true, models: []parallelworks.ModelEntry{{ID: "claude-code/haiku"}, {ID: "claude-code/opus"}}}
	open := func() *modelPickerSurface {
		p := newModelPickerSurface(t.Context(), nil, &combinedTestModels{model: "claude-code/opus"}, sessionModel, false)
		p.refresh()
		p.closed()
		platform.from, claude.from = p, p
		return p
	}
	p := open()
	p.update(platform)
	p.update(claude)
	if got := p.models[p.cursor].ID; got != "claude-code/opus" {
		t.Errorf("cursor on %q, want the current model once its catalog landed", got)
	}
	p = open()
	p.update(platform)
	p.update(tea.KeyPressMsg{Code: tea.KeyDown})
	p.update(claude)
	if got := p.models[p.cursor].ID; got != "o:p/b" {
		t.Errorf("cursor on %q, want it left where the user moved it", got)
	}
}

func TestModelPickerPageKeysPageTheCursor(t *testing.T) {
	models := make([]parallelworks.ModelEntry, 30)
	for i := range models {
		models[i] = parallelworks.ModelEntry{ID: fmt.Sprintf("model-%d", i)}
	}
	p := loadedModelPicker(t, &stubModels{}, sessionModel, models...)
	p.cursor = 10
	res, _ := p.update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if p.cursor >= 10 {
		t.Errorf("pgup did not page the model cursor up: got %d, want < 10", p.cursor)
	}
	if res.page != "" {
		t.Errorf("pgup went to the transcript (%q); the list pages itself", res.page)
	}
	up := p.cursor
	p.update(tea.KeyPressMsg{Code: tea.KeyDown})
	if p.cursor != up+1 {
		t.Errorf("down arrow did not move the model cursor: got %d, want %d", p.cursor, up+1)
	}
}
