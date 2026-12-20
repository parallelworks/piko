package tui

import (
	"context"
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

type antigravityTestModels struct {
	combinedTestModels
	signedOut bool
	asked     int
}

func (s *antigravityTestModels) AntigravityModels(context.Context, bool) ([]parallelworks.ModelEntry, error) {
	s.asked++
	if s.signedOut {
		return nil, errors.New("Antigravity is not signed in; run `agy login` in a terminal on this computer, then try again")
	}
	return []parallelworks.ModelEntry{{ID: "acp/antigravity/gemini-4-neon", Name: new("Gemini Neon"), OwnedBy: "Antigravity", ProviderName: new("Antigravity"), ToolCallingMode: "native"}}, nil
}

func TestPickerOffersAntigravityModelsForTheSession(t *testing.T) {
	svc := &antigravityTestModels{}
	p := newModelPickerSurface(t.Context(), nil, svc, sessionModel, false)
	batch := p.start(&modelCatalog{})().(tea.BatchMsg)
	sources := batch[1]().(tea.BatchMsg)
	require.Len(t, sources, 3)
	p.update(sources[2]())
	require.Len(t, p.models, 1)
	require.Equal(t, "acp/antigravity/gemini-4-neon", p.models[0].ID)
	res, _ := p.pick()
	require.True(t, res.close)
	require.Equal(t, "acp/antigravity/gemini-4-neon", svc.model)
	require.Equal(t, "acp/antigravity/gemini-4-neon", svc.savedModel)
	p.closed()
}

func TestPickerSaysToSignInToAntigravity(t *testing.T) {
	svc := &antigravityTestModels{signedOut: true}
	p := newModelPickerSurface(t.Context(), nil, svc, sessionModel, false)
	batch := p.start(&modelCatalog{})().(tea.BatchMsg)
	sources := batch[1]().(tea.BatchMsg)
	p.update(sources[2]())
	require.Empty(t, p.models)
	require.Len(t, p.notes, 1)
	require.Contains(t, p.notes[0], "Antigravity models: Antigravity is not signed in")
	require.Contains(t, p.notes[0], "agy login")
	p.closed()
}

func TestSubagentPickerLeavesOutAntigravity(t *testing.T) {
	svc := &antigravityTestModels{}
	p := newModelPickerSurface(t.Context(), nil, svc, subagentModel, false)
	batch := p.start(&modelCatalog{})().(tea.BatchMsg)
	msg := batch[1]()
	if sources, ok := msg.(tea.BatchMsg); ok {
		for _, source := range sources {
			p.update(source())
		}
	} else {
		p.update(msg)
	}
	require.Zero(t, svc.asked)
	p.closed()
}

func TestGoldenAntigravityModels(t *testing.T) {
	m := sizedFS(t, goldenFS(t), 80, 24)
	svc := &antigravityTestModels{combinedTestModels: combinedTestModels{stubModels: stubModels{model: "acp/antigravity/gemini-4-neon"}}}
	p := newModelPickerSurface(t.Context(), nil, svc, sessionModel, false)
	p.gen = 1
	p.sources = 3
	p.want = svc.model
	p.update(pickerCatalogMsg{from: p, gen: 1, models: []parallelworks.ModelEntry{{ID: "person:platform/gpt-5.2", Name: new("GPT-5.2"), OwnedBy: "Platform", ToolCallingMode: "native"}}})
	p.update(pickerCatalogMsg{from: p, gen: 1, claude: true, models: []parallelworks.ModelEntry{{ID: "claude-code/sonnet", Name: new("Sonnet"), OwnedBy: "Claude subscription", ToolCallingMode: "native"}}})
	p.update(pickerCatalogMsg{from: p, gen: 1, antigravity: true, models: []parallelworks.ModelEntry{
		{ID: "acp/antigravity/gemini-4-neon", Name: new("Gemini Neon"), OwnedBy: "Antigravity", ProviderName: new("Antigravity"), ToolCallingMode: "native"},
		{ID: "acp/antigravity/gemini-4-carbon", Name: new("Gemini Carbon"), OwnedBy: "Antigravity", ProviderName: new("Antigravity"), ToolCallingMode: "native"},
		{ID: "acp/antigravity/claude-opus-5-5", Name: new("Claude Opus 5.5"), OwnedBy: "Antigravity", ProviderName: new("Antigravity"), ToolCallingMode: "native"},
	}})
	m.openSurface(p)
	snapshot(t, m)
}
