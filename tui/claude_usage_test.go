package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func accountPanelBeforeUsage(t *testing.T) (FSModel, *accountTestAgent, tea.Cmd) {
	t.Helper()
	agent := accountFixture()
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Commands: []SlashCommandInfo{{Name: "claude-code"}}}), 80, 24)
	m.claudeUsageCache().location = time.UTC
	m.composer.textarea.SetValue("/claude-code")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(FSModel)
	var usage tea.Cmd
	for _, message := range collectCmdMsgs(cmd) {
		if _, ok := message.(claudeAccountsMsg); ok {
			next, usage = m.Update(message)
			m = next.(FSModel)
		}
	}
	return m, agent, usage
}

func TestClaudeAccountPanelShowsNamesBeforeUsage(t *testing.T) {
	m, agent, pending := accountPanelBeforeUsage(t)
	text := ansi.Strip(m.View().Content)
	if agent.usageRequests != 0 || !strings.Contains(text, "default") || !strings.Contains(text, "work") || !strings.Contains(text, "Loading usage…") || strings.Contains(text, "% used") {
		t.Fatalf("panel waited for usage or invented a usage value:\n%s", text)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	if !strings.Contains(ansi.Strip(m.View().Content), "Loading usage…") {
		t.Fatal("details did not open while usage was pending")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft})
	m = landAccountCommands(t, m, pending)
	text = strings.Join(strings.Fields(ansi.Strip(m.View().Content)), " ")
	if agent.usageRequests != 1 || !strings.Contains(text, "week 20% used") || !strings.Contains(text, "Fri Oct 30 5:00PM UTC") || requireSurface[*claudeAccountsSurface](t, m).tabs[0].(*claudeAccountsTab).cursor != 1 {
		t.Fatalf("usage/reset arrival lost data or moved the selection:\n%s", text)
	}
}

func TestClaudeAccountPrefetchStartsAtClaAndReusesCache(t *testing.T) {
	agent := accountFixture()
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Commands: []SlashCommandInfo{{Name: "claude-code"}}}), 80, 24)
	m.claudeUsageCache().location = time.UTC
	m.composer.textarea.SetValue("/cl")
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if agent.nameRequests != 1 || agent.usageRequests != 1 || m.composer.value() != "/cla" {
		t.Fatal("/cla did not prefetch account data")
	}
	m.composer.textarea.SetValue("ordinary text")
	next, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = next.(FSModel)
	m.composer.textarea.SetValue("/claude-code")
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if agent.nameRequests != 1 || agent.usageRequests != 1 || !strings.Contains(ansi.Strip(m.View().Content), "week 99% used") {
		t.Fatal("opening the panel discarded the prefetched cache")
	}
	agent.accounts[0].WeeklyUsedPercent = new(41.0)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if agent.nameRequests != 2 || agent.usageRequests != 2 || !strings.Contains(ansi.Strip(m.View().Content), "week 41% used") {
		t.Fatal("explicit refresh did not update the cache")
	}
}

func TestClaudeUsageRefreshIgnoresAnOlderReply(t *testing.T) {
	m, agent, pending := accountPanelBeforeUsage(t)
	var old claudeAccountUsageMsg
	for _, msg := range collectCmdMsgs(pending) {
		if reply, ok := msg.(claudeAccountUsageMsg); ok {
			old = reply
		}
	}
	agent.accounts[0].WeeklyUsedPercent = new(41.0)
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = landAccountCommands(t, next.(FSModel), cmd)
	next, _ = m.Update(old)
	m = next.(FSModel)
	text := ansi.Strip(m.View().Content)
	if !strings.Contains(text, "week 41% used") || strings.Contains(text, "week 99% used") {
		t.Fatal("a stale usage response replaced fresh data")
	}
}

func TestClaudeUsageDistinguishesUnknownLimitsFromLoading(t *testing.T) {
	cache := &claudeAccountUsageCache{accounts: map[string]serverapi.ClaudeAccount{"known": {Name: "known"}}, loadedAt: time.Now(), location: time.UTC}
	if text := cache.summary("known"); strings.Contains(text, "Loading") || strings.Contains(text, "0%") {
		t.Fatalf("unknown limits were shown as loading or zero: %s", text)
	}
	if text := cache.summary("missing"); !strings.Contains(text, "not registered") {
		t.Fatal("an unknown account looked like pending usage")
	}
}

func wideAccountUsageModel(t *testing.T) FSModel {
	t.Helper()
	agent := accountFixture()
	agent.accounts[1].Name = "giraffesyo@personal"
	for _, name := range []string{"giraffesyo@pw", "bob@work", "personal"} {
		account := agent.accounts[1]
		account.Name = name
		agent.accounts = append(agent.accounts, account)
	}
	for i := range agent.accounts {
		agent.accounts[i].FiveHourUsedPercent = new(0.0)
		agent.accounts[i].FiveHourResetsAt = nil
	}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Banner: "pw code", Commands: []SlashCommandInfo{{Name: "claude-code"}}}), 140, 24)
	m.claudeUsageCache().location = time.UTC
	m.composer.textarea.SetValue("/claude-code us")
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	return landAccountCommands(t, next.(FSModel), cmd)
}

func TestClaudeAccountUsageUsesAvailableWidthAndOmitsUnknownResets(t *testing.T) {
	m := wideAccountUsageModel(t)
	if len(m.composer.claudeCompletion.names) != 5 {
		t.Fatal("account suggestions were not loaded")
	}
	text := ansi.Strip(m.View().Content)
	if strings.Contains(text, "not reported") || strings.Contains(text, "more") {
		t.Fatalf("missing reset text or tall rows crowded out accounts:\n%s", text)
	}
	for _, name := range m.composer.claudeCompletion.names {
		found := false
		for line := range strings.SplitSeq(text, "\n") {
			if strings.Contains(line, name) && strings.Contains(line, "5h 0% used · week") && strings.Contains(line, "Fri Oct 30 5:00PM UTC") {
				found = true
			}
		}
		if !found {
			t.Fatalf("account %s did not fit on a single line:\n%s", name, text)
		}
	}
}

func TestGoldenClaudeAccountCompletionWide(t *testing.T) {
	snapshot(t, wideAccountUsageModel(t))
}

func TestGoldenClaudeAccountUsagePending(t *testing.T) {
	m, _, _ := accountPanelBeforeUsage(t)
	snapshot(t, m)
}

func completedAccountModel(t *testing.T, width int) FSModel {
	t.Helper()
	m, _ := accountCompletionModel(t, width)
	for _, r := range " gi" {
		m = fsKey(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	return m
}

func TestGoldenClaudeAccountCompletedUsage(t *testing.T) {
	snapshot(t, completedAccountModel(t, 80))
}

func TestGoldenClaudeAccountCompletedUsageNarrow(t *testing.T) {
	snapshot(t, completedAccountModel(t, 40))
}
