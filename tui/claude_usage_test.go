package tui

import (
	"slices"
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
	m.claudeUsageCache().now = claudeUsageTestNow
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
	if agent.usageRequests != 0 || !strings.Contains(text, "default") || !strings.Contains(text, "work") || !strings.Contains(text, "Loading usage…") || strings.Contains(text, "resets in") {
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
	if agent.usageRequests != 1 || !strings.Contains(text, "week 20%, resets in 1d 21h") || requireSurface[*claudeAccountsSurface](t, m).tabs[0].(*claudeAccountsTab).cursor != 1 {
		t.Fatalf("usage/reset arrival lost data or moved the selection:\n%s", text)
	}
}

func TestClaudeAccountPrefetchStartsAtClaAndReusesCache(t *testing.T) {
	agent := accountFixture()
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Commands: []SlashCommandInfo{{Name: "claude-code"}}}), 80, 24)
	m.claudeUsageCache().now = claudeUsageTestNow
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
	if agent.nameRequests != 1 || agent.usageRequests != 1 || !strings.Contains(ansi.Strip(m.View().Content), "week 99%,") {
		t.Fatal("opening the panel discarded the prefetched cache")
	}
	agent.accounts[0].WeeklyUsedPercent = new(41.0)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if agent.nameRequests != 2 || agent.usageRequests != 2 || !strings.Contains(ansi.Strip(m.View().Content), "week 41%,") {
		t.Fatal("explicit refresh did not update the cache")
	}
	if !slices.Equal(agent.usageRefresh, []bool{false, true}) {
		t.Fatalf("ctrl+r did not ask the daemon to refresh: %v", agent.usageRefresh)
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
	if !strings.Contains(text, "week 41%,") || strings.Contains(text, "week 99%,") {
		t.Fatal("a stale usage response replaced fresh data")
	}
}

func TestClaudeUsageDistinguishesUnknownLimitsFromLoading(t *testing.T) {
	cache := &claudeAccountUsageCache{accounts: map[string]serverapi.ClaudeAccount{"known": {Name: "known"}}, loadedAt: time.Now(), now: claudeUsageTestNow}
	if text := cache.summary("known"); strings.Contains(text, "Loading") || strings.Contains(text, "0%") {
		t.Fatalf("unknown limits were shown as loading or zero: %s", text)
	}
	if text := cache.summary("missing"); !strings.Contains(text, "not registered") {
		t.Fatal("an unknown account looked like pending usage")
	}
	fetched := claudeUsageTestNow().Add(-5 * time.Minute)
	cache.accounts["known"] = serverapi.ClaudeAccount{Name: "known", FetchedAt: &fetched, Refreshing: true}
	if text := cache.summary("known"); strings.Contains(text, "Loading") {
		t.Fatalf("refreshing an account without global limits showed it as loading: %s", text)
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
	m.claudeUsageCache().now = claudeUsageTestNow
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
			if strings.Contains(line, name) && strings.Contains(line, "5h 0% · week") && strings.Contains(line, "resets in 1d 21h") {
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

func TestClaudeUsageShowsCachedRowsAndPollsWhileTheDaemonRefreshes(t *testing.T) {
	agent := accountFixture()
	fetched := claudeUsageTestNow().Add(-5 * time.Minute)
	for i := range agent.accounts {
		agent.accounts[i].FetchedAt, agent.accounts[i].Refreshing = &fetched, true
	}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Commands: []SlashCommandInfo{{Name: "claude-code"}}}), 100, 24)
	m.claudeUsageCache().now = claudeUsageTestNow
	m.composer.textarea.SetValue("/claude-code")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAccountCommands(t, next.(FSModel), cmd)
	text := ansi.Strip(m.View().Content)
	if !strings.Contains(text, "week 99%, resets in 1d 21h · updated 5m ago (refreshing)") || !strings.Contains(text, "Refreshing usage…") {
		t.Fatalf("cached rows were not shown with their age while refreshing:\n%s", text)
	}
	requests := agent.usageRequests
	next, cmd = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if agent.usageRequests != requests {
		t.Fatal("the panel asked again before the poll interval")
	}

	now := claudeUsageTestNow()
	for i := range agent.accounts {
		agent.accounts[i].FetchedAt, agent.accounts[i].Refreshing = &now, false
	}
	agent.accounts[0].WeeklyUsedPercent = new(41.0)
	cache := m.claudeUsageCache()
	next, cmd = m.Update(claudeAccountUsagePollMsg{gen: cache.gen - 1})
	if m = landAccountCommands(t, next.(FSModel), cmd); agent.usageRequests != requests || cache.pollDue {
		t.Fatal("a tick from an earlier request started another poll loop")
	}
	next, cmd = m.Update(claudeAccountUsagePollMsg{gen: cache.gen})
	m = landAccountCommands(t, next.(FSModel), cmd)
	text = ansi.Strip(m.View().Content)
	if agent.usageRequests != requests+1 || !strings.Contains(text, "week 41%, resets in 1d 21h") || strings.Contains(text, "refreshing") || strings.Contains(text, "Refreshing") || strings.Contains(text, " ago") || cache.polling {
		t.Fatalf("the refreshed usage did not replace the cached rows:\n%s", text)
	}
	if slices.Contains(agent.usageRefresh, true) {
		t.Fatal("opening the panel forced a refresh")
	}
}

func TestClaudeAccountUsageLinesUseRelativeResets(t *testing.T) {
	now := claudeUsageTestNow()
	for _, test := range []struct {
		name    string
		account serverapi.ClaudeAccount
		want    string
	}{
		{"both", serverapi.ClaudeAccount{FiveHourUsedPercent: new(70.0), FiveHourResetsAt: new(now.Add(65 * time.Minute)), WeeklyUsedPercent: new(37.4), WeeklyResetsAt: new(now.Add(51*time.Hour + 20*time.Minute))}, "5h 70%, resets in 1h 5m · week 37%, resets in 2d 3h"},
		{"minutes", serverapi.ClaudeAccount{FiveHourUsedPercent: new(1.0), FiveHourResetsAt: new(now.Add(59*time.Minute + 59*time.Second))}, "5h 1%, resets in 59m"},
		{"seconds", serverapi.ClaudeAccount{FiveHourUsedPercent: new(1.0), FiveHourResetsAt: new(now.Add(30 * time.Second))}, "5h 1%, resets in <1m"},
		{"past", serverapi.ClaudeAccount{WeeklyUsedPercent: new(100.0), WeeklyResetsAt: new(now.Add(-time.Minute))}, "week 100%, resets now"},
		{"no reset", serverapi.ClaudeAccount{FiveHourUsedPercent: new(0.0)}, "5h 0%"},
		{"no percent", serverapi.ClaudeAccount{WeeklyResetsAt: new(now.Add(2 * time.Hour))}, "week resets in 2h 0m"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := strings.Join(claudeAccountUsageLines(test.account, now), " · "); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}
