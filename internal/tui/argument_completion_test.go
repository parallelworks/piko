package tui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func argumentFS(t *testing.T, agent AgentRunner, draft string) FSModel {
	t.Helper()
	m := sizedFS(t, NewFullscreenModel(Config{
		Ctx: t.Context(), Agent: agent, Banner: Banner{Note: "piko"},
		Commands: []SlashCommandInfo{
			{Name: "effort", Usage: "/effort [level]"},
			{Name: "allocation", Usage: "/allocation [name]"},
			{Name: "skills", Usage: "/skills [action] [name]"},
			{Name: "goal", Usage: "/goal [condition]"},
		},
	}), 80, 24)
	m.composer.setValue(draft)
	return m
}

func argumentNames(m FSModel) []string {
	var names []string
	for _, cmd := range m.composer.filteredCommands() {
		names = append(names, cmd.Name)
	}
	return names
}

func TestArgumentCompletionOnlyForActiveInvocations(t *testing.T) {
	for _, draft := range []string{"/effort", " /effort h", "try /skills d", "/efforts ", "/effort h\nmore", "/effort h\u2028more", "/goal effort", "/skills reload ", "/skills d ", "/skills nope ", "/allocation "} {
		m := argumentFS(t, &stubAgent{}, draft)
		require.Nil(t, m.refreshArguments(), draft)
		require.Nil(t, m.composer.arguments, draft)
	}
	m := argumentFS(t, &stubAgent{}, "/effort h")
	m.composer.commands = nil
	require.Nil(t, m.refreshArguments())
	require.Nil(t, m.composer.arguments)
}

func TestEffortCompletion(t *testing.T) {
	agent := &stubAgent{effort: "high"}
	m := argumentFS(t, agent, "/eff")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, "/effort ", m.composer.value())
	require.Equal(t, []string{"effort low", "effort medium", "effort high", "effort xhigh", "effort max"}, argumentNames(m))
	require.Equal(t, "current", m.composer.filteredCommands()[2].Description)
	agent.effort = "medium"
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, "current", m.composer.filteredCommands()[1].Description)
	require.Empty(t, m.composer.filteredCommands()[2].Description)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, []string{"effort medium"}, agent.slashCalls)

	for query, want := range map[string]string{"HiG": "high", "xhi": "xhigh", "minimal": "minimal", "unknown": "unknown"} {
		agent := &stubAgent{}
		m := argumentFS(t, agent, "/effort "+query)
		m.refreshArguments()
		fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
		require.Equal(t, []string{"effort " + want}, agent.slashCalls)
	}
}

func TestArgumentCompletionBareEnter(t *testing.T) {
	for _, name := range []string{"effort", "skills", "allocation"} {
		agent := &stubAgent{model: "org:test/model"}
		m := argumentFS(t, agent, "/"+name+" ")
		m.refreshArguments()
		if name == "allocation" {
			m.landArgumentOptions(argumentOptionsMsg{from: m.composer.arguments, all: []argumentOption{{value: "lab"}}})
		}
		require.True(t, m.paletteActive())
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
		require.Empty(t, agent.slashCalls)
		require.Nil(t, m.composer.arguments)
		switch name {
		case "effort":
			requireSurface[*effortSurface](t, m)
		case "skills":
			requireSurface[*skillsSurface](t, m)
		case "allocation":
			requireSurface[*allocationPickerSurface](t, m)
		}
	}
}

func TestAllocationCompletion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"name":"lab west","used":12.5,"total":100,"allowed":["ai"]},
			{"name":"lab","used":20,"estimatedUsed":80,"total":100,"unit":"credits"},
			{"name":"north"},{"name":"lab\ninvalid"},{"name":"lab\u2028invalid"},{"name":"lab "},
			{"name":"lab folder","nonChargeable":true},{"name":"lab spent","usable":false},
			{"name":"lab storage","allowed":["storage"]}
		]`))
	}))
	defer server.Close()
	for _, action := range []string{"typed", "move", "tab"} {
		agent := &stubAgent{model: "org:test/model"}
		m := argumentFS(t, agent, "/allocation ")
		m.client = parallelworks.NewClient(server.URL)
		load := m.refreshArguments()
		require.NotNil(t, load)
		m.composer.setValue("/allocation LAb")
		require.Nil(t, m.refreshArguments())
		next, _ := m.Update(load())
		m = next.(FSModel)
		require.Equal(t, []string{"allocation lab west", "allocation lab"}, argumentNames(m))
		view := ansi.Strip(m.View().Content)
		require.Contains(t, view, "$12.50 / $100.00 used")
		require.Contains(t, view, "80.00 / 100.00 credits used")
		want := "LAb"
		switch action {
		case "move":
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
			want = "lab"
		case "tab":
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
			require.Equal(t, "/allocation lab west ", m.composer.value())
			require.False(t, m.paletteActive())
			require.NotContains(t, ansi.Strip(m.View().Content), "[name]")
			want = "lab west"
		}
		fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
		require.Equal(t, []string{"allocation " + want}, agent.slashCalls)
	}
}

func TestAllocationCompletionRejectsStaleResults(t *testing.T) {
	agent := &stubAgent{model: "org:test/model"}
	m := argumentFS(t, agent, "/allocation lab")
	require.NotNil(t, m.refreshArguments())
	old := m.composer.arguments
	m.client = parallelworks.NewClient("http://new")
	require.NotNil(t, m.refreshArguments())
	m.landArgumentOptions(argumentOptionsMsg{from: old, all: []argumentOption{{value: "lab-east"}}})
	require.False(t, m.paletteActive())
	agent.model = "me:test/model"
	require.Nil(t, m.refreshArguments())
	require.Nil(t, m.composer.arguments)
}

func TestSkillCompletionActions(t *testing.T) {
	status := skillsTestStatus()
	status.Skills = append(status.Skills, SkillInfo{Name: "saved", Command: true, Trust: serverapi.SkillTrustSaved})
	for verb, want := range map[string][]string{
		"enable":  {"skills enable notes"},
		"disable": {"skills disable code-review", "skills disable deploy"},
		"trust":   {"skills trust deploy", "skills trust setup-env"},
		"untrust": {"skills untrust saved"},
	} {
		m := argumentFS(t, &stubAgent{skillsStatus: status}, "/skills "+verb+" ")
		load := m.refreshArguments()
		require.NotNil(t, load)
		next, _ := m.Update(load())
		require.Equal(t, want, argumentNames(next.(FSModel)))
	}
}

func TestSkillCompletionAdvancesAndRequiresAChoice(t *testing.T) {
	for _, key := range []rune{tea.KeyTab, tea.KeyEnter} {
		agent := &stubAgent{skillsStatus: skillsTestStatus()}
		m := argumentFS(t, agent, "/skills ")
		require.Nil(t, m.refreshArguments())
		require.Equal(t, []string{"skills reload", "skills enable", "skills disable", "skills trust", "skills untrust"}, argumentNames(m))
		m = fsKey(t, m, tea.KeyPressMsg{Code: 't', Text: "t"})
		next, cmd := m.Update(tea.KeyPressMsg{Code: key})
		m = next.(FSModel)
		require.Equal(t, "/skills trust ", m.composer.value())
		require.Empty(t, agent.slashCalls)
		for _, msg := range collectCmdMsgs(cmd) {
			if options, ok := msg.(argumentOptionsMsg); ok {
				m.landArgumentOptions(options)
			}
		}
		require.Len(t, argumentNames(m), 2)
		want := "skills trust dep"
		if key == tea.KeyTab {
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
			want = "skills trust setup-env"
			require.Equal(t, "/"+want+" ", m.composer.value())
			require.False(t, m.paletteActive())
		} else {
			m.composer.setValue("/skills trust dep")
			require.Nil(t, m.refreshArguments())
			require.Equal(t, []string{"skills trust deploy"}, argumentNames(m))
		}
		_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		collectCmdMsgs(cmd)
		require.Equal(t, []string{want}, agent.slashCalls)
	}
}

func TestSkillCompletionVerbs(t *testing.T) {
	for query, action := range map[string]string{"e": "enable", "D": "disable", "un": "untrust"} {
		m := argumentFS(t, &stubAgent{}, "/skills "+query)
		m.refreshArguments()
		require.Equal(t, []string{"skills " + action}, argumentNames(m))
	}
	m := argumentFS(t, &stubAgent{}, "/skills re")
	m.refreshArguments()
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, "/skills reload ", m.composer.value())
	require.False(t, m.paletteActive())
	require.NotContains(t, ansi.Strip(m.View().Content), "[action]")
}

func TestSkillCompletionEmptyAndExplicitSelection(t *testing.T) {
	agent := &stubAgent{skillsStatus: skillsTestStatus()}
	m := argumentFS(t, agent, "/skills untrust ")
	load := m.refreshArguments()
	next, _ := m.Update(load())
	m = next.(FSModel)
	require.False(t, m.paletteActive())
	require.Contains(t, ansi.Strip(m.View().Content), "No skills to untrust")
	m.composer.setValue("/skills enable ote")
	load = m.refreshArguments()
	next, _ = m.Update(load())
	m = next.(FSModel)
	require.Equal(t, []string{"skills enable notes"}, argumentNames(m))
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	collectCmdMsgs(cmd)
	require.Equal(t, []string{"skills enable notes"}, agent.slashCalls)
}

type skillCompletionAgent struct {
	*stubAgent
	requestErr error
}

func (a *skillCompletionAgent) SkillsStatus(ctx context.Context) (SkillsStatus, error) {
	a.requestErr = ctx.Err()
	return a.stubAgent.SkillsStatus(ctx)
}

func TestSkillCompletionDismissalAndFailure(t *testing.T) {
	agent := &skillCompletionAgent{stubAgent: &stubAgent{skillsStatus: skillsTestStatus()}}
	m := argumentFS(t, agent, "/skills disable ")
	load := m.refreshArguments()
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	require.Equal(t, "/skills disable ", m.composer.value())
	require.False(t, m.clearArmed)
	reply := load()
	require.ErrorIs(t, agent.requestErr, context.Canceled)
	m.composer.setValue("/skills enable ")
	load = m.refreshArguments()
	next, _ := m.Update(reply)
	m = next.(FSModel)
	require.False(t, m.paletteActive())
	require.Contains(t, ansi.Strip(m.View().Content), "Loading skills…")
	agent.skillsErr = errors.New("unavailable")
	next, _ = m.Update(load())
	m = next.(FSModel)
	require.Contains(t, ansi.Strip(m.View().Content), "Could not load skills")
	require.Nil(t, m.refreshArguments())
}

func TestGoldenArgumentCompletion(t *testing.T) {
	for _, width := range []int{40, 80} {
		for _, name := range []string{"effort", "allocation", "skills", "skills trust"} {
			t.Run(strconv.Itoa(width)+"/"+name, func(t *testing.T) {
				agent := &stubAgent{model: "org:test/model", effort: "high", skillsStatus: skillsTestStatus()}
				m := argumentFS(t, agent, "/"+name+" ")
				load := m.refreshArguments()
				if name == "allocation" {
					m.landArgumentOptions(argumentOptionsMsg{from: m.composer.arguments, all: []argumentOption{
						{value: "lab-west", description: "$12.50 / $100.00 used"}, {value: "staging"},
					}})
				} else if load != nil {
					m.landArgumentOptions(load().(argumentOptionsMsg))
				}
				snapshot(t, sizedFS(t, m, width, 18))
			})
		}
	}
}
