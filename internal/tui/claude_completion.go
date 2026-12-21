package tui

import (
	"context"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

type claudeAccountNameService interface {
	ClaudeAccountNames(context.Context) ([]string, error)
}

type claudeAccountCompletion struct {
	names    []string
	loading  bool
	loaded   bool
	gen      int
	cancel   context.CancelFunc
	err      error
	loadedAt time.Time
}

type claudeAccountNamesMsg struct {
	gen   int
	names []string
	err   error
}

func claudeAccountPrefetch(value string) bool {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return false
	}
	command := strings.ToLower(fields[0])
	return len(command) >= len("/cla") && strings.HasPrefix("/claude-code", command)
}

// claudeUseFields are value's fields without use's --all, so `use --all <name>` completes as `use <name>` does.
func claudeUseFields(value string) []string {
	fields := strings.Fields(value)
	if len(fields) > 2 && fields[1] == "use" && fields[2] == "--all" {
		return slices.Delete(fields, 2, 3)
	}
	return fields
}

// claudeUseCompletion is what a completed account name follows, keeping a typed --all.
func claudeUseCompletion(value string) string {
	if len(claudeUseFields(value)) < len(strings.Fields(value)) {
		return "claude-code use --all "
	}
	return "claude-code use "
}

func claudeAccountQuery(value string) (string, bool) {
	if !strings.HasPrefix(value, "/claude-code ") || strings.Contains(value, "\n") {
		return "", false
	}
	fields := claudeUseFields(value)
	if len(fields) < 2 || len(fields) > 3 || fields[1] != "use" {
		return "", false
	}
	if len(fields) == 2 {
		return "", true
	}
	if strings.HasSuffix(value, " ") || strings.HasSuffix(value, "\t") {
		return "", false
	}
	return fields[2], true
}

func (m *FSModel) refreshClaudeAccountCompletions() tea.Cmd {
	c := &m.composer.claudeCompletion
	_, available := m.composer.knownCommand("claude-code")
	typing := available && claudeAccountPrefetch(m.composer.value())
	if !typing || !m.composerActive() || m.composer.shell || m.composer.browsingHistory() {
		if c.loading {
			if c.cancel != nil {
				c.cancel()
			}
			c.loading, c.cancel = false, nil
			c.gen++
		}
		if c.err != nil {
			c.loaded, c.err = false, nil
		}
		return nil
	}
	if c.loading || (c.loaded && time.Since(c.loadedAt) < time.Minute) {
		return nil
	}
	svc, ok := m.sessions[0].agent.(claudeAccountNameService)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	c.cancel, c.loading = cancel, true
	c.gen++
	gen := c.gen
	return func() tea.Msg {
		defer cancel()
		names, err := svc.ClaudeAccountNames(ctx)
		return claudeAccountNamesMsg{gen: gen, names: names, err: err}
	}
}

func (m *FSModel) landClaudeAccountNames(msg claudeAccountNamesMsg) {
	c := &m.composer.claudeCompletion
	if msg.gen != c.gen || !c.loading {
		return
	}
	_, choosingAccount := claudeAccountQuery(m.composer.value())
	selected := ""
	if choices := m.composer.filteredCommands(); choosingAccount && m.composer.palettePicker.cursor < len(choices) {
		selected = choices[m.composer.palettePicker.cursor].Name
	}
	c.names, c.err, c.loadedAt = msg.names, msg.err, time.Now()
	c.loading, c.loaded, c.cancel = false, true, nil
	if choosingAccount {
		choices := m.composer.filteredCommands()
		if i := slices.IndexFunc(choices, func(choice SlashCommandInfo) bool { return choice.Name == selected }); i >= 0 {
			m.composer.palettePicker.cursor = i
		} else {
			m.composer.palettePicker.resetTop()
		}
	}
}
