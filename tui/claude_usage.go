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
	ClaudeAccounts(context.Context) ([]serverapi.ClaudeAccount, error)
}

type claudeAccountUsageCache struct {
	accounts map[string]serverapi.ClaudeAccount
	loadedAt time.Time
	loading  bool
	gen      int
	cancel   context.CancelFunc
	err      error
	location *time.Location
}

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

func (c *claudeAccountUsageCache) summary(name string) string {
	location := time.Local
	if c != nil && c.location != nil {
		location = c.location
	}
	account := c.account(name)
	if c != nil && account.Error == "" && !account.SignInRequired && account.FiveHourUsedPercent == nil && account.WeeklyUsedPercent == nil && account.FiveHourResetsAt == nil && account.WeeklyResetsAt == nil {
		if _, loaded := c.accounts[name]; loaded {
			return "Global limits not reported · → details"
		}
	}
	text := strings.Join(claudeAccountUsageLines(account, location), " · ")
	if c != nil && c.loading {
		if _, loaded := c.accounts[name]; loaded {
			text += " (refreshing)"
		}
	}
	return text
}

func (c *claudeAccountUsageCache) invalidate() {
	if c.cancel != nil {
		c.cancel()
	}
	c.loading, c.loadedAt, c.cancel = false, time.Time{}, nil
	c.err = nil
	c.gen++
}

func (m *FSModel) refreshClaudeUsage() tea.Cmd {
	c := m.claudeUsageCache()
	typing := claudeAccountPrefetch(m.composer.value())
	_, completed := completedClaudeAccount(m.composer.value())
	panel, opened := m.host.owner().(*claudeAccountsSurface)
	namesReady := m.composer.claudeCompletion.loaded && m.composer.claudeCompletion.err == nil
	wanted := (m.composerActive() && !m.composer.shell && !m.composer.browsingHistory() && ((typing && namesReady) || completed)) || (opened && len(panel.tabs[0].(*claudeAccountsTab).accounts) > 0)
	if !wanted || c.loading || (!c.loadedAt.IsZero() && time.Since(c.loadedAt) < time.Minute) {
		return nil
	}
	svc, ok := m.sessions[0].agent.(claudeAccountUsageService)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	c.cancel, c.loading = cancel, true
	c.gen++
	gen := c.gen
	return func() tea.Msg {
		defer cancel()
		accounts, err := svc.ClaudeAccounts(ctx)
		return claudeAccountUsageMsg{gen: gen, accounts: accounts, err: err}
	}
}

func (c *claudeAccountUsageCache) land(msg claudeAccountUsageMsg) {
	if msg.gen != c.gen || !c.loading {
		return
	}
	if msg.err == nil {
		c.accounts = make(map[string]serverapi.ClaudeAccount, len(msg.accounts))
		for _, account := range msg.accounts {
			c.accounts[account.Name] = account
		}
	}
	c.err, c.loadedAt, c.loading, c.cancel = msg.err, time.Now(), false, nil
}

func completedClaudeAccount(value string) (string, bool) {
	fields := strings.Fields(value)
	if len(fields) == 3 && fields[0] == "/claude-code" && fields[1] == "use" && (strings.HasSuffix(value, " ") || strings.HasSuffix(value, "\t")) {
		return fields[2], true
	}
	return "", false
}

func claudeAccountUsageLines(account serverapi.ClaudeAccount, location *time.Location) []string {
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
			text = fmt.Sprintf("%s %.0f%% used", label, *percent)
		}
		if reset != nil {
			text += " (resets " + reset.In(location).Format("Mon Jan 2 3:04PM MST") + ")"
		}
		return text
	}
	var limits []string
	for _, value := range []string{limit("5h", account.FiveHourUsedPercent, account.FiveHourResetsAt), limit("week", account.WeeklyUsedPercent, account.WeeklyResetsAt)} {
		if value != "" {
			limits = append(limits, value)
		}
	}
	return limits
}
