package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func landAccountNameCommands(t *testing.T, m FSModel, cmd tea.Cmd) FSModel {
	t.Helper()
	return landAccountCommands(t, m, cmd)
}

func accountCompletionModel(t *testing.T, width int) (FSModel, *accountTestAgent) {
	t.Helper()
	agent := accountFixture()
	agent.accounts[1].Name = "giraffesyo@pw"
	agent.paletteCommands = []SlashCommandInfo{{Name: "claude-code", Usage: "/claude-code [login <name>|use <name>]"}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Commands: agent.PaletteCommands(), Banner: Banner{Note: "piko"}}), width, 24)
	m.claudeUsageCache().now = claudeUsageTestNow
	m.composer.textarea.SetValue("/claude-code us")
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	return landAccountNameCommands(t, next.(FSModel), cmd), agent
}

func TestClaudeAccountCompletionUsesPaletteAndTab(t *testing.T) {
	m, agent := accountCompletionModel(t, 80)
	if !m.paletteActive() || agent.nameRequests != 1 || m.host.owner() != nil {
		t.Fatal("typing use did not show the account suggestions")
	}
	if text := ansi.Strip(m.View().Content); !strings.Contains(text, "giraffesyo@pw") || !strings.Contains(text, "default") {
		t.Fatalf("missing account choices:\n%s", text)
	}
	for _, r := range " gi" {
		m = fsKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if choices := m.composer.filteredCommands(); len(choices) != 1 || choices[0].Usage != "giraffesyo@pw" || agent.nameRequests != 1 {
		t.Fatal("filtering refetched or lost the account names")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.composer.value() != "/claude-code use giraffesyo@pw " {
		t.Fatalf("tab produced %q", m.composer.value())
	}
	text := ansi.Strip(m.View().Content)
	if strings.Contains(text, "[login <name>|use <name>]") || !strings.Contains(text, "resets in 1d 21h") || !strings.Contains(text, "week 20%,") {
		t.Fatalf("completed account hint lost usage/reset data or showed generic syntax:\n%s", text)
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if agent.account != "giraffesyo@pw" || len(agent.selections) != 1 || m.host.owner() != nil {
		t.Fatal("the completed command did not select the account and return to the composer")
	}
}

func TestClaudeAccountCompletionKeepsUseAll(t *testing.T) {
	m, _ := accountCompletionModel(t, 80)
	for _, r := range " --all gi" {
		m = fsKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.composer.value() != "/claude-code use --all giraffesyo@pw " {
		t.Fatalf("tab produced %q", m.composer.value())
	}
}

func TestClaudeAccountCompletionEnterSelectsHighlightedAccount(t *testing.T) {
	for _, test := range []struct {
		navigate bool
		want     string
	}{{false, "default"}, {true, "giraffesyo@pw"}} {
		m, agent := accountCompletionModel(t, 80)
		if test.navigate {
			m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
		}
		next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = landAccountCommands(t, next.(FSModel), cmd)
		if len(agent.selections) != 1 || agent.selections[0] != test.want {
			t.Fatalf("enter selected %v, want %s", agent.selections, test.want)
		}
		if m.host.owner() != nil {
			t.Fatal("selecting from the suggestions left a panel open")
		}
	}
}

func TestClaudeAccountCompletionCancelsAndIgnoresStaleReplies(t *testing.T) {
	agent := accountFixture()
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Commands: []SlashCommandInfo{{Name: "claude-code"}}}), 80, 24)
	m.claudeUsageCache().now = claudeUsageTestNow
	m.composer.textarea.SetValue("/claude-code us")
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	m = next.(FSModel)
	m.composer.textarea.SetValue("other text")
	next, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = landAccountNameCommands(t, next.(FSModel), cmd)
	if m.paletteActive() || len(m.composer.claudeCompletion.names) != 0 || m.composer.value() != "other text" {
		t.Fatal("stale account discovery replaced the current input")
	}
}

func TestClaudeAccountCompletionErrorCanBeDismissed(t *testing.T) {
	for _, width := range []int{80, 40} {
		agent := accountFixture()
		agent.nameError = errors.New("restart the piko daemon to load account suggestions")
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Commands: []SlashCommandInfo{{Name: "claude-code"}}}), width, 24)
		m.claudeUsageCache().now = claudeUsageTestNow
		m.composer.textarea.SetValue("/claude-code us")
		next, cmd := m.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
		m = landAccountNameCommands(t, next.(FSModel), cmd)
		if text := strings.Join(strings.Fields(ansi.Strip(m.View().Content)), " "); !strings.Contains(text, "restart the piko daemon") || strings.Contains(text, "Open /claude-code") {
			t.Fatalf("the daemon restart instruction was hidden:\n%s", text)
		}
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
		if strings.Contains(strings.Join(strings.Fields(ansi.Strip(m.View().Content)), " "), "restart the piko daemon") || m.composer.value() != "/claude-code use" {
			t.Fatal("escape did not dismiss the account suggestions and preserve the draft")
		}
	}
}

func TestClaudeAccountPrefetchKeepsSlashCommandSelection(t *testing.T) {
	agent := accountFixture()
	agent.paletteCommands = []SlashCommandInfo{{Name: "claude-code"}, {Name: "clarify"}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Commands: agent.PaletteCommands()}), 80, 24)
	m.composer.textarea.SetValue("/cl")
	next, pending := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyDown})
	selected := m.composer.filteredCommands()[m.composer.palettePicker.cursor].Name
	cursor := m.composer.palettePicker.cursor
	m = landAccountCommands(t, m, pending)
	choices := m.composer.filteredCommands()
	if len(choices) != 2 || m.composer.palettePicker.cursor != cursor || choices[m.composer.palettePicker.cursor].Name != selected {
		t.Fatal("account prefetch moved the slash command selection")
	}
}

func TestGoldenClaudeAccountCompletion(t *testing.T) {
	m, _ := accountCompletionModel(t, 80)
	snapshot(t, m)
}
func TestGoldenClaudeAccountCompletionNarrow(t *testing.T) {
	m, _ := accountCompletionModel(t, 40)
	snapshot(t, m)
}

func TestClaudeAccountCompletionsDisappearWithTheCommand(t *testing.T) {
	m, agent := accountCompletionModel(t, 80)
	requests := agent.nameRequests
	agent.paletteCommands = []SlashCommandInfo{{Name: "model"}}
	m.composer.reloadCommands(agent)
	m.composer.textarea.SetValue("/claude-code use ")
	if choices := m.composer.filteredCommands(); len(choices) != 0 {
		t.Fatalf("disabled command still offered cached accounts: %v", choices)
	}
	m = landAccountNameCommands(t, m, m.refreshClaudeAccountCompletions())
	if agent.nameRequests != requests {
		t.Fatal("disabled command fetched account names")
	}
}
