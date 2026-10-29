package tui

import (
	"context"
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/require"
)

type endpointTestModels struct {
	combinedTestModels
	refreshes  []bool
	stale      bool
	localCalls int
}

func (s *endpointTestModels) LocalModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	s.localCalls++
	return s.combinedTestModels.LocalModels(ctx, refresh)
}

func (s *endpointTestModels) EndpointModels(_ context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	s.refreshes = append(s.refreshes, refresh)
	var err error
	if s.stale {
		err = errors.New("lab: discovery failed (showing cached models)")
	}
	return []parallelworks.ModelEntry{{ID: "inference-server/lab/org/coder", OwnedBy: "Inference server: lab (configuration saved on host)", ToolCallingMode: "native"}}, err
}

func TestEndpointPickerRefreshesExplicitlyAndKeepsStaleChoices(t *testing.T) {
	svc := &endpointTestModels{}
	svc.stale = true
	p := newModelPickerSurface(t.Context(), nil, svc, sessionModel, false)
	batch := p.start(&modelCatalog{})().(tea.BatchMsg)
	sources := batch[1]().(tea.BatchMsg)
	p.update(sources[2]())
	require.Len(t, p.models, 1)
	require.False(t, p.loading())
	require.Contains(t, p.notes[0], "showing cached models")
	batch = p.refresh()().(tea.BatchMsg)
	sources = batch[1]().(tea.BatchMsg)
	p.update(sources[2]())
	require.Equal(t, []bool{false, true}, svc.refreshes)
	require.Len(t, p.models, 1)
	p.closed()
}

func TestCombinedPickerKeepsEndpointsUsableWithoutPlatformOrClaude(t *testing.T) {
	for _, target := range []modelTarget{sessionModel, subagentModel} {
		svc := &endpointTestModels{}
		svc.failure = true
		p := newModelPickerSurface(t.Context(), nil, svc, target, false)
		batch := p.start(&modelCatalog{})().(tea.BatchMsg)
		sources := batch[1]().(tea.BatchMsg)
		expectedSources := 2
		if target == sessionModel {
			expectedSources++
		}
		require.Len(t, sources, expectedSources)
		p.update(sources[len(sources)-1]())
		require.False(t, p.loading(), "endpoints must not wait for network catalogs")
		require.Len(t, p.models, 1)
		p.update(sources[0]())
		if target == sessionModel {
			p.update(sources[1]())
			require.Equal(t, 1, svc.localCalls)
		} else {
			require.Zero(t, svc.localCalls, "Claude subagents need account and instruction support before being offered")
		}
		require.Len(t, p.models, 1, "unavailable catalogs removed the host's endpoint")
		require.Len(t, p.notes, expectedSources-1)
		p.update(pickerCatalogMsg{from: p, gen: p.gen - 1, endpoint: true})
		require.Len(t, p.models, 1, "stale refresh cleared the endpoint")
		res, _ := p.pick()
		require.True(t, res.close)
		if target == sessionModel {
			require.Equal(t, "inference-server/lab/org/coder", svc.model)
			require.Equal(t, "inference-server/lab/org/coder", svc.savedModel)
		} else {
			require.Equal(t, "inference-server/lab/org/coder", svc.subagentModel)
		}
	}
}
