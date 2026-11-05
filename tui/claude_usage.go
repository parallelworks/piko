package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

type claudeAccountUsageService interface {
	ClaudeAccounts(context.Context, bool) ([]serverapi.ClaudeAccount, error)
}

const (
	claudeUsageFresh = time.Minute
	claudeUsagePoll  = time.Second
)

type claudeAccountUsageCache struct {
	accounts map[string]serverapi.ClaudeAccount
	loadedAt time.Time
	loading  bool
	force    bool
	// polling is set while the daemon reports accounts it is still refreshing; pollDue once the poll tick fires.
	polling bool
	pollDue bool
	gen     int
	cancel  context.CancelFunc
	err     error
	now     func() time.Time
}

type claudeAccountUsagePollMsg struct{ gen int }

type claudeAccountUsageMsg struct {
	gen      int
	accounts []serverapi.ClaudeAccount
	err      error
}

func (m *FSModel) claudeUsageCache() *claudeAccountUsageCache {
	if m.composer.claudeUsage == nil {
		m.composer.claudeUsage = &claudeAccountUsageCache{}
	}
	return m.composer.claudeUsage
}

func (c *claudeAccountUsageCache) account(name string) serverapi.ClaudeAccount {
	if c != nil {
		if c.err != nil {
			return serverapi.ClaudeAccount{Name: name, Error: c.err.Error()}
		}
		if account, ok := c.accounts[name]; ok {
			return account
		}
		if !c.loadedAt.IsZero() && !c.loading {
			return serverapi.ClaudeAccount{Name: name, Error: "Account is not registered; open /claude-code to add it"}
		}
	}
	return serverapi.ClaudeAccount{Name: name}
}

func (c *claudeAccountUsageCache) clock() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

// refreshing is false while only the poll that follows the daemon's own refresh is out.
func (c *claudeAccountUsageCache) refreshing(name string) bool {
	if c == nil {
		return false
	}
	account, loaded := c.accounts[name]
	return loaded && (account.Refreshing || c.loading && !c.polling)
}

func (c *claudeAccountUsageCache) summary(name string) string {
	now := c.clock()
	account := c.account(name)
	if c != nil && account.Error == "" && !account.SignInRequired && (!account.Refreshing || account.FetchedAt != nil) && account.FiveHourUsedPercent == nil && account.WeeklyUsedPercent == nil && account.FiveHourResetsAt == nil && account.WeeklyResetsAt == nil {
		if _, loaded := c.accounts[name]; loaded {
			return "Global limits not reported · → details"
		}
	}
	text := strings.Join(claudeAccountUsageLines(account, now), " · ")
	if account.FetchedAt != nil && account.Error == "" && now.Sub(*account.FetchedAt) >= claudeUsageFresh {
		text += " · " + formatUsageWait(now.Sub(*account.FetchedAt)) + " ago"
	}
	if c.refreshing(name) && (account.FiveHourUsedPercent != nil || account.WeeklyUsedPercent != nil || account.Error != "") {
		text += " (refreshing)"
	}
	return text
}

// invalidate drops the answer and has the next read refresh every account in the daemon too.
func (c *claudeAccountUsageCache) invalidate() {
	if c.cancel != nil {
		c.cancel()
	}
	c.loading, c.loadedAt, c.cancel = false, time.Time{}, nil
	c.err, c.force, c.polling, c.pollDue = nil, true, false, false
	c.gen++
}

func (m *FSModel) refreshClaudeUsage() tea.Cmd {
	c := m.claudeUsageCache()
	typing := claudeAccountPrefetch(m.composer.value())
	_, completed := completedClaudeAccount(m.composer.value())
	panel, opened := m.host.owner().(*claudeAccountsSurface)
	namesReady := m.composer.claudeCompletion.loaded && m.composer.claudeCompletion.err == nil
	wanted := (m.composerActive() && !m.composer.shell && !m.composer.browsingHistory() && ((typing && namesReady) || completed)) || (opened && len(panel.tabs[0].(*claudeAccountsTab).accounts) > 0)
	if !wanted || c.loading {
		return nil
	}
	if !c.loadedAt.IsZero() && !c.force && time.Since(c.loadedAt) < claudeUsageFresh && (!c.polling || !c.pollDue) {
		return nil
	}
	svc, ok := m.sessions[0].agent.(claudeAccountUsageService)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	c.cancel, c.loading = cancel, true
	force := c.force
	c.force, c.pollDue = false, false
	c.gen++
	gen := c.gen
	return func() tea.Msg {
		defer cancel()
		accounts, err := svc.ClaudeAccounts(ctx, force)
		return claudeAccountUsageMsg{gen: gen, accounts: accounts, err: err}
	}
}

// land keeps the reply and, while the daemon is still refreshing accounts, wakes the loop to ask again.
func (c *claudeAccountUsageCache) land(msg claudeAccountUsageMsg) tea.Cmd {
	if msg.gen != c.gen || !c.loading {
		return nil
	}
	c.polling = false
	if msg.err == nil {
		c.accounts = make(map[string]serverapi.ClaudeAccount, len(msg.accounts))
		for _, account := range msg.accounts {
			c.accounts[account.Name] = account
			c.polling = c.polling || account.Refreshing
		}
	}
	c.err, c.loadedAt, c.loading, c.cancel = msg.err, time.Now(), false, nil
	if !c.polling {
		return nil
	}
	gen := c.gen
	return tea.Tick(claudeUsagePoll, func(time.Time) tea.Msg { return claudeAccountUsagePollMsg{gen: gen} })
}

// pollTick ignores a tick from before the latest request, which would otherwise start a second poll loop.
func (c *claudeAccountUsageCache) pollTick(msg claudeAccountUsagePollMsg) {
	if msg.gen == c.gen {
		c.pollDue = true
	}
}

func completedClaudeAccount(value string) (string, bool) {
	fields := strings.Fields(value)
	if len(fields) == 3 && fields[0] == "/claude-code" && fields[1] == "use" && (strings.HasSuffix(value, " ") || strings.HasSuffix(value, "\t")) {
		return fields[2], true
	}
	return "", false
}

func claudeAccountUsageLines(account serverapi.ClaudeAccount, now time.Time) []string {
	if account.SignInRequired {
		return []string{"Not signed in · press l in /claude-code"}
	}
	if account.Error != "" {
		return []string{sanitizePanelText(account.Error)}
	}
	if account.FiveHourUsedPercent == nil && account.WeeklyUsedPercent == nil && account.FiveHourResetsAt == nil && account.WeeklyResetsAt == nil {
		return []string{"Loading usage…"}
	}
	limit := func(label string, percent *float64, reset *time.Time) string {
		if percent == nil && reset == nil {
			return ""
		}
		text := label
		if percent != nil {
			text = fmt.Sprintf("%s %.0f%%", label, *percent)
		}
		if reset == nil {
			return text
		}
		if percent != nil {
			text += ","
		}
		if wait := reset.Sub(now); wait > 0 {
			return text + " resets in " + formatUsageWait(wait)
		}
		return text + " resets now"
	}
	var limits []string
	for _, value := range []string{limit("5h", account.FiveHourUsedPercent, account.FiveHourResetsAt), limit("week", account.WeeklyUsedPercent, account.WeeklyResetsAt)} {
		if value != "" {
			limits = append(limits, value)
		}
	}
	return limits
}

// formatUsageWait renders 5m, 1h 5m or 2d 3h, rounding down to the unit shown.
func formatUsageWait(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}
