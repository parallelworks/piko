package tui

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func modelCompletionFS(t *testing.T, agent AgentRunner, width int) FSModel {
	t.Helper()
	return sizedFS(t, NewFullscreenModel(Config{
		Ctx: t.Context(), Agent: agent, Banner: Banner{Note: "piko"},
		Commands: []SlashCommandInfo{{Name: "model", Usage: "/model [model-name]"}},
	}), width, 24)
}

func cachedModelCompletion(t *testing.T, width int, query string) FSModel {
	t.Helper()
	m := modelCompletionFS(t, &stubAgent{}, width)
	m.catalog.models = []parallelworks.ModelEntry{
		{ID: "org:openai/gpt-5-mini", Name: new("GPT-5 Mini")},
		{ID: "org:openai/gpt-5", Name: new("GPT-5")},
		{ID: "me:lab/coder", Name: new("Local Coder")},
		{ID: "me:lab/chat-only", ToolCallingMode: "none"},
		ownedModel("me:broken/gpt-5", "me", "broken"),
	}
	m.catalog.issues = newProviderIssueSet([]parallelworks.ProviderIssue{issue("me", "broken", "unreachable", "")})
	m.composer.setValue("/mod")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, "/model ", m.composer.value())
	require.Len(t, m.composer.filteredCommands(), 3)
	for _, r := range query {
		m = fsKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return m
}

func TestModelCompletionTabAndEscape(t *testing.T) {
	m := cachedModelCompletion(t, 80, "5 Mi")
	require.True(t, m.paletteActive())
	require.Nil(t, m.host.owner())
	require.Len(t, m.composer.filteredCommands(), 1)
	view := ansi.Strip(m.View().Content)
	require.Contains(t, view, "GPT-5 Mini")
	require.Contains(t, view, "org:openai/gpt-5-mini")
	require.NotContains(t, view, "[model-name]")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	require.Equal(t, "/model 5 Mi", m.composer.value())
	require.False(t, m.paletteActive())
	require.False(t, m.clearArmed)
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'n', Text: "n"})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, "/model org:openai/gpt-5-mini ", m.composer.value())
	require.False(t, m.paletteActive())
	require.NotContains(t, ansi.Strip(m.View().Content), "[model-name]")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, []string{"model org:openai/gpt-5-mini"}, m.agent.(*stubAgent).slashCalls)
}

func TestModelCompletionEnter(t *testing.T) {
	for _, tc := range []struct {
		query string
		move  bool
		want  string
	}{
		{"", false, ""},
		{"", true, "org:openai/gpt-5"},
		{"pT-5", false, "org:openai/gpt-5-mini"},
		{"pT-5", true, "org:openai/gpt-5"},
		{"org:openai/gpt-5", false, "org:openai/gpt-5"},
		{"org:openai/gpt-5", true, "org:openai/gpt-5-mini"},
		{"org:openai/gpt", false, "org:openai/gpt"},
		{"org:openai/gpt", true, "org:openai/gpt-5"},
		{"unlisted", false, "unlisted"},
	} {
		t.Run(fmt.Sprintf("%s/move=%t", tc.query, tc.move), func(t *testing.T) {
			m := cachedModelCompletion(t, 80, tc.query)
			if tc.move {
				m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
			}
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
			if tc.want == "" {
				requireSurface[*modelPickerSurface](t, m)
				require.Empty(t, m.agent.(*stubAgent).slashCalls)
			} else {
				require.Nil(t, m.host.owner())
				require.Equal(t, []string{"model " + tc.want}, m.agent.(*stubAgent).slashCalls)
			}
		})
	}
}

func TestModelCompletionShorthand(t *testing.T) {
	for _, tc := range []struct{ session, typed, exact, other string }{
		{"claude-code/opus", "sonnet", "claude-code/sonnet", "org:lab/sonnet-5"},
		{"acp/antigravity/gemini-4-carbon", "gemini-4-neon", "acp/antigravity/gemini-4-neon", "org:lab/gemini-4-neon-lite"},
	} {
		for _, move := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/move=%t", tc.typed, move), func(t *testing.T) {
				agent := &stubAgent{model: tc.session}
				m := modelCompletionFS(t, agent, 80)
				m.catalog.models = []parallelworks.ModelEntry{{ID: tc.other}, {ID: tc.exact}}
				m.composer.setValue("/model " + tc.typed)
				m.refreshArguments()
				require.Equal(t, "model "+tc.exact, m.composer.filteredCommands()[0].Name)
				want := "model " + tc.typed
				if move {
					m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
					want = "model " + tc.other
				}
				m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
				require.Equal(t, []string{want}, agent.slashCalls)
			})
		}
	}
}

func TestModelCompletionToolAvailabilityChanges(t *testing.T) {
	m := cachedModelCompletion(t, 80, "chat")
	require.False(t, m.paletteActive())
	m.agent.(*stubAgent).noTools = true
	require.Nil(t, m.refreshArguments())
	require.Equal(t, []string{"model me:lab/chat-only"}, argumentNames(m))
	m.agent.(*stubAgent).noTools = false
	require.Nil(t, m.refreshArguments())
	require.False(t, m.paletteActive())
}

func TestModelCompletionNoMatchAndDisabledCommand(t *testing.T) {
	m := cachedModelCompletion(t, 40, "unlisted")
	require.Contains(t, ansi.Strip(m.View().Content), "No matching models")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	require.NotContains(t, ansi.Strip(m.View().Content), "No matching models")
	require.Equal(t, "/model unlisted", m.composer.value())
	for _, draft := range []string{"/model", "/models ", "try /model g", "/model g\nmore", "!/model g"} {
		m.composer.setValue(draft)
		require.Nil(t, m.refreshArguments())
		require.Nil(t, m.composer.arguments)
	}
	m.composer.setValue("/model g")
	m.composer.commands = nil
	require.Nil(t, m.refreshArguments())
	require.False(t, m.paletteActive())
}

type completionAgent struct {
	*stubAgent
	requests  []context.Context
	refreshes []bool
}

func (*completionAgent) UsesUnifiedModelPicker() bool { return true }
func (*completionAgent) HasLocalModels() bool         { return false }
func (a *completionAgent) LocalModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	a.requests = append(a.requests, ctx)
	a.refreshes = append(a.refreshes, refresh)
	return []parallelworks.ModelEntry{{ID: "claude-code/sonnet"}}, nil
}
func (a *completionAgent) EndpointModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	a.requests = append(a.requests, ctx)
	a.refreshes = append(a.refreshes, refresh)
	return []parallelworks.ModelEntry{{ID: "inference-server/lab/coder"}}, nil
}

func TestModelCompletionDiscoveryKeepsSelectionVisible(t *testing.T) {
	agent := &completionAgent{stubAgent: &stubAgent{}}
	m := modelCompletionFS(t, agent, 40)
	m.composer.setValue("/model ")
	cmd := m.refreshArguments()
	require.Equal(t, "Loading models…", m.composer.arguments.hint)
	var platform pickerCatalogMsg
	for _, msg := range collectCmdMsgs(cmd) {
		result := msg.(pickerCatalogMsg)
		if !result.claude && !result.endpoint {
			platform = result
			continue
		}
		next, _ := m.Update(result)
		m = next.(FSModel)
	}
	require.Len(t, m.composer.filteredCommands(), 2)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	platform.err = nil
	for i := range 12 {
		platform.models = append(platform.models, parallelworks.ModelEntry{ID: fmt.Sprintf("org:lab/model-%d", i)})
	}
	next, _ := m.Update(platform)
	m = next.(FSModel)
	require.Contains(t, ansi.Strip(m.View().Content), "coder")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, []string{"model inference-server/lab/coder"}, agent.slashCalls)
	require.Equal(t, []bool{false, false}, agent.refreshes)
}

func TestModelCompletionIgnoresOldClientMetadata(t *testing.T) {
	m := modelCompletionFS(t, &stubAgent{}, 80)
	next, _ := m.Update(modelMetadataLoadedMsg{
		client: new(parallelworks.Client),
		Models: []parallelworks.ModelEntry{{ID: "org:old/model"}},
	})
	m = next.(FSModel)
	require.Nil(t, m.catalog.models)
}

func TestModelCompletionCancelsStaleDiscovery(t *testing.T) {
	agent := &completionAgent{stubAgent: &stubAgent{}}
	m := modelCompletionFS(t, agent, 80)
	m.composer.setValue("/model ")
	pending := collectCmdMsgs(m.refreshArguments())
	m.composer.setValue("/model son")
	require.Nil(t, m.refreshArguments(), "typing shouldn't start more discovery")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	require.Equal(t, "/model son", m.composer.value())
	for _, ctx := range agent.requests {
		require.ErrorIs(t, ctx.Err(), context.Canceled)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'n', Text: "n"})
	for _, msg := range pending {
		next, _ := m.Update(msg)
		m = next.(FSModel)
	}
	require.False(t, m.paletteActive())
	require.Contains(t, ansi.Strip(m.View().Content), "Loading models…")
	old := m.composer.arguments.models
	agent.sessionID = "new-session"
	require.NotNil(t, m.refreshArguments())
	require.NotSame(t, old, m.composer.arguments.models)
	require.Nil(t, old.cancel)
}

func TestGoldenModelCompletion(t *testing.T) {
	for _, width := range []int{80, 40} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			snapshot(t, cachedModelCompletion(t, width, "gpt"))
		})
	}
}
