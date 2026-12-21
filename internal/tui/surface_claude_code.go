package tui

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/serverapi"
)

type claudeAccountService interface {
	claudeAccountNameService
	ClaudeAccounts(context.Context, bool) ([]serverapi.ClaudeAccount, error)
	ClaudeAccount() string
	SelectClaudeAccount(context.Context, string) error
	ClaudeLoginCommand(string) (*exec.Cmd, func(), error)
	RemoveClaudeAccount(context.Context, string) error
}

type claudeAccountsMsg struct {
	from     *claudeAccountsTab
	gen      int
	accounts []serverapi.ClaudeAccount
	err      error
}
type claudeAccountSelectedMsg struct {
	from  *claudeAccountsTab
	name  string
	err   error
	close bool
	// current is the account the session uses once the switch lands, read off the update loop: it can read settings from disk.
	current string
}
type claudeAccountRemovedMsg struct {
	from *claudeAccountsTab
	name string
	err  error
}
type claudeLoginDoneMsg struct {
	from *claudeAccountsTab
	name string
	err  error
}

type claudeAccountsSurface struct{ tabbedPanel }

func (*claudeAccountsSurface) interrupt() (surfaceResult, tea.Cmd) {
	return surfaceResult{close: true}, nil
}

func newClaudeAccountsSurface(ctx context.Context, svc claudeAccountService, usage *claudeAccountUsageCache) *claudeAccountsSurface {
	t := &claudeAccountsTab{ctx: ctx, svc: svc, usage: usage, fetch: newListFetch("Loading Claude accounts...")}
	t.setRows(1, func(int) string { return "" })
	return &claudeAccountsSurface{name: "claude-code", tabs: []tab{t}}
}

type claudeAccountsTab struct {
	picker
	ctx          context.Context
	svc          claudeAccountService
	fetch        listFetch
	cancel       context.CancelFunc
	gen          int
	accounts     []serverapi.ClaudeAccount
	note         string
	edit         bool
	name         textinput.Model
	detail       bool
	scroll       lineScroll
	rows         int
	selecting    bool
	removing     bool
	confirm      string
	focusAccount string
	usage        *claudeAccountUsageCache
}

func (*claudeAccountsTab) title() string { return "Claude Code" }
func (t *claudeAccountsTab) hint() string {
	if t.edit {
		return "enter sign in · esc back"
	}
	if t.detail {
		return "↑/↓ scroll · l sign in · esc back"
	}
	if t.confirm != "" {
		return "y remove · any other key keeps it"
	}
	return "↑/↓ move · enter use · → usage\nl sign in · a add · d remove · ctrl+r refresh · esc close"
}
func (t *claudeAccountsTab) closed() {
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
}
func (t *claudeAccountsTab) refresh() tea.Cmd {
	t.closed()
	if t.gen > 0 {
		t.usage.invalidate()
	}
	ctx, cancel := context.WithCancel(t.ctx)
	t.cancel = cancel
	t.gen++
	gen := t.gen
	return t.fetch.start(func() tea.Msg {
		defer cancel()
		names, err := t.svc.ClaudeAccountNames(ctx)
		accounts := make([]serverapi.ClaudeAccount, len(names))
		for i, name := range names {
			accounts[i] = serverapi.ClaudeAccount{Name: name}
		}
		return claudeAccountsMsg{from: t, gen: gen, accounts: accounts, err: err}
	})
}

// selectAccount closes the panel once the switch lands when close is set, as a pick from the list does.
func (t *claudeAccountsTab) selectAccount(name string, close bool) tea.Cmd {
	if t.selecting {
		return nil
	}
	t.selecting = true
	return func() tea.Msg {
		err := t.svc.SelectClaudeAccount(t.ctx, name)
		msg := claudeAccountSelectedMsg{from: t, name: name, err: err, close: close}
		if err == nil {
			msg.current = t.svc.ClaudeAccount()
		}
		return msg
	}
}

// claudeUseFailedMsg is a /claude-code use the daemon refused, such as for an account that needs signing in, which the panel takes up on that account.
type claudeUseFailedMsg struct {
	name string
	err  error
}

// useClaudeAccount switches without the panel, as typing the account's name says which one.
func useClaudeAccount(ctx context.Context, svc claudeAccountService, name string) tea.Cmd {
	return func() tea.Msg {
		if err := svc.SelectClaudeAccount(ctx, name); err != nil {
			return claudeUseFailedMsg{name: name, err: err}
		}
		return claudeAccountSelectedMsg{name: name, current: svc.ClaudeAccount()}
	}
}

type claudeAccountMover interface {
	MoveClaudeAccountSessions(ctx context.Context, from, to string) ([]string, error)
}

// claudeUseArgs reads `use [--all] <name>`.
func claudeUseArgs(words []string) (name string, all, ok bool) {
	if len(words) < 2 || words[0] != "use" {
		return "", false, false
	}
	rest := slices.DeleteFunc(slices.Clone(words[1:]), func(w string) bool { return w == "--all" })
	if len(rest) != 1 {
		return "", false, false
	}
	return rest[0], len(rest) < len(words)-1, true
}

// useClaudeAccountEverywhere switches as useClaudeAccount does, then moves the daemon's other sessions on the account this one leaves to name as well.
func useClaudeAccountEverywhere(ctx context.Context, svc claudeAccountService, name string) tea.Cmd {
	mover, ok := svc.(claudeAccountMover)
	if !ok {
		return useClaudeAccount(ctx, svc, name)
	}
	// Read on the event loop: a theme switch rewrites dimStyle there while the command runs.
	dim := dimStyle
	return func() tea.Msg {
		from := svc.ClaudeAccount()
		if err := svc.SelectClaudeAccount(ctx, name); err != nil {
			return claudeUseFailedMsg{name: name, err: err}
		}
		selected := claudeAccountSelectedMsg{name: name, current: svc.ClaudeAccount()}
		if strings.EqualFold(from, name) {
			return selected
		}
		moved, err := mover.MoveClaudeAccountSessions(ctx, from, name)
		notice := noticeMsg{text: movedSessionsNotice(len(moved), from, name), style: dim}
		if err != nil {
			notice = noticeMsg{text: "Other sessions stay on " + from + ": " + err.Error(), style: errorStyle}
		}
		return tea.BatchMsg{func() tea.Msg { return selected }, func() tea.Msg { return notice }}
	}
}

func movedSessionsNotice(moved int, from, to string) string {
	switch moved {
	case 0:
		return "No other session uses " + from
	case 1:
		return "Moved 1 other session to " + to
	}
	return fmt.Sprintf("Moved %d other sessions to %s", moved, to)
}

func (t *claudeAccountsTab) confirmRemove(name string) {
	if name == "" || name == "default" {
		t.note = "default is your own Claude login; sign out of it with `claude auth logout`."
		return
	}
	t.confirm = name
	t.note = "Remove " + name + "? It is signed out of Claude Code and deleted from this computer."
}
func (t *claudeAccountsTab) remove(name string) tea.Cmd {
	t.removing = true
	t.note = "Removing " + name + "…"
	return func() tea.Msg {
		err := t.svc.RemoveClaudeAccount(t.ctx, name)
		return claudeAccountRemovedMsg{from: t, name: name, err: err}
	}
}
func (t *claudeAccountsTab) login(name string) tea.Cmd {
	cmd, release, err := t.svc.ClaudeLoginCommand(name)
	if err != nil {
		t.note = err.Error()
		t.detail = false
		return nil
	}
	return execProcess(cmd, func(err error) tea.Msg {
		release()
		return claudeLoginDoneMsg{from: t, name: name, err: err}
	})
}
func (t *claudeAccountsTab) add() tea.Cmd {
	t.edit = true
	t.name = newRuleInput("")
	t.name.Placeholder = "work"
	t.name.CharLimit = 64
	t.note = ""
	return t.name.Focus()
}
func (t *claudeAccountsTab) current() *serverapi.ClaudeAccount {
	if t.cursor < 0 || t.cursor >= len(t.accounts) {
		return nil
	}
	account := t.usage.account(t.accounts[t.cursor].Name)
	return &account
}
func (t *claudeAccountsTab) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tabShownMsg:
		if t.gen == 0 {
			return surfaceResult{}, t.refresh()
		}
	case claudeAccountsMsg:
		if msg.from == t && msg.gen == t.gen {
			t.fetch.pending = false
			if msg.err == nil {
				t.accounts = msg.accounts
			}
			t.setRows(len(t.accounts)+1, func(int) string { return "" })
			t.cursor = min(t.cursor, len(t.accounts))
			if msg.err != nil {
				t.note = msg.err.Error()
			}
			t.focusFromUsage()
		}
	case claudeAccountUsageMsg:
		if msg.gen == t.usage.gen {
			t.focusFromUsage()
		}
	case claudeAccountSelectedMsg:
		if msg.from == t {
			t.selecting = false
			if msg.err != nil {
				t.note = msg.err.Error()
				t.focusAccount = msg.name
				return surfaceResult{}, t.refresh()
			}
			t.note = "Using " + msg.name
			if msg.current != msg.name {
				t.note = "Will use " + msg.name + " after the current turn"
			}
			return surfaceResult{close: msg.close}, nil
		}
	case claudeAccountRemovedMsg:
		if msg.from == t {
			t.removing = false
			t.note = "Removed " + msg.name
			if msg.err != nil {
				t.note = msg.err.Error()
			}
			return surfaceResult{}, t.refresh()
		}
	case claudeLoginDoneMsg:
		if msg.from == t {
			if msg.err != nil {
				t.note = "Sign-in did not complete: " + msg.err.Error()
				t.detail = false
				return surfaceResult{}, t.refresh()
			}
			t.note = "Signed in to " + msg.name
			return surfaceResult{}, tea.Batch(t.selectAccount(msg.name, false), t.refresh())
		}
	case spinner.TickMsg:
		return surfaceResult{}, t.fetch.tick(msg)
	case tea.KeyPressMsg:
		return t.handleKey(msg)
	}
	return surfaceResult{}, nil
}

func (t *claudeAccountsTab) focusFromUsage() {
	if t.focusAccount == "" || t.usage.loading || t.usage.loadedAt.IsZero() || len(t.accounts) == 0 {
		return
	}
	for i, account := range t.accounts {
		if account.Name == t.focusAccount {
			if t.usage.account(account.Name).Refreshing {
				return
			}
			t.cursor = i
			if t.usage.account(account.Name).SignInRequired {
				t.note = claudeSignInNotice
			}
			break
		}
	}
	t.focusAccount = ""
}
func (t *claudeAccountsTab) handleKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	if name := t.confirm; name != "" {
		t.confirm, t.note = "", ""
		if msg.String() == "y" {
			return surfaceResult{}, t.remove(name)
		}
		return surfaceResult{}, nil
	}
	if t.edit {
		switch msg.String() {
		case "esc":
			t.edit = false
			return surfaceResult{}, nil
		case "enter":
			name := strings.TrimSpace(t.name.Value())
			if name == "" {
				t.note = "Enter an account name."
				return surfaceResult{}, nil
			}
			t.edit = false
			return surfaceResult{}, t.login(name)
		}
		var cmd tea.Cmd
		t.name, cmd = t.name.Update(msg)
		return surfaceResult{}, cmd
	}
	if t.detail {
		switch msg.String() {
		case "l":
			if a := t.current(); a != nil {
				return surfaceResult{}, t.login(a.Name)
			}
		case "esc", "left":
			t.detail = false
		case "up", "k":
			t.scroll.move(-1)
		case "down", "j":
			t.scroll.move(1)
		case "pgup":
			t.scroll.move(-max(t.rows-1, 1))
		case "pgdown":
			t.scroll.move(max(t.rows-1, 1))
		}
		return surfaceResult{}, nil
	}
	switch {
	case key.Matches(msg, pickerKeys.dismiss):
		return surfaceResult{close: true}, nil
	case msg.String() == "ctrl+r":
		return surfaceResult{}, t.refresh()
	case msg.String() == "a":
		return surfaceResult{}, t.add()
	}
	if t.fetch.pending || t.selecting || t.removing {
		return surfaceResult{}, nil
	}
	switch msg.String() {
	case "right":
		if t.current() != nil {
			t.detail = true
			t.scroll = lineScroll{}
		}
		return surfaceResult{}, nil
	case "l":
		if a := t.current(); a != nil {
			return surfaceResult{}, t.login(a.Name)
		}
	case "d":
		if a := t.current(); a != nil {
			t.confirmRemove(a.Name)
		}
		return surfaceResult{}, nil
	}
	switch t.navigate(msg, pickerNav{budget: t.rows}) {
	case pickerActivate:
		return surfaceResult{}, t.activate()
	case pickerDismiss:
		return surfaceResult{close: true}, nil
	}
	return surfaceResult{}, nil
}

const claudeSignInNotice = "Not signed in. Press l to sign in."

func (t *claudeAccountsTab) activate() tea.Cmd {
	if a := t.current(); a != nil {
		if a.SignInRequired {
			t.note = claudeSignInNotice
			return nil
		}
		return t.selectAccount(a.Name, true)
	}
	return t.add()
}

func (t *claudeAccountsTab) body(width, height int) string {
	t.rows = max(height-2, 1)
	if t.edit {
		t.name.SetWidth(max(width-2, 1))
		return "Account name\n" + t.name.View() + "\n\n" + dimStyle.Render(wrapPanelText(t.note, width, 0))
	}
	if t.detail {
		if a := t.current(); a != nil {
			facts := []string{a.Name}
			for _, fact := range []string{a.Email, a.Plan} {
				if fact != "" {
					facts = append(facts, fact)
				}
			}
			text := strings.Join(facts, "\n")
			if a.Usage != "" {
				text += "\n\n" + a.Usage
			} else if a.Error == "" {
				text += "\n\n" + t.usage.summary(a.Name)
			}
			if a.Error != "" {
				if a.SignInRequired {
					text += "\n\n" + claudeSignInNotice
				} else {
					text += "\n\n" + a.Error
				}
			}
			return t.scroll.window(ansi.Wrap(sanitizePanelText(text), max(width, 1), ""), height)
		}
	}
	if t.fetch.pending {
		return t.fetch.view()
	}
	var b strings.Builder
	t.rowHeight = func(i int) int { return strings.Count(t.accountRow(i, false, width), "\n") + 1 }
	t.followCursor(t.rows)
	t.writeRows(&b, t.rows, width, func(i int, selected bool) string { return t.accountRow(i, selected, width) }, nil)
	note := t.note
	if note == "" && t.usage.err != nil {
		note = t.usage.err.Error()
	}
	if note == "" && slices.ContainsFunc(t.accounts, func(a serverapi.ClaudeAccount) bool { return t.usage.refreshing(a.Name) }) {
		note = "Refreshing usage…"
	}
	if note != "" {
		b.WriteString("\n" + dimStyle.Render(truncateLine(sanitizeLabel(note), width)))
	}
	return strings.TrimSuffix(b.String(), "\n")
}
func (t *claudeAccountsTab) accountRow(i int, selected bool, width int) string {
	if i == len(t.accounts) {
		return rowMarker(selected) + rowText("Add account…", selected)
	}
	a := t.usage.account(t.accounts[i].Name)
	label := a.Name
	if a.Name == t.svc.ClaudeAccount() {
		label += " (selected)"
	}
	if a.Email != "" {
		label += " · " + a.Email
	}
	if a.Plan != "" {
		label += " · " + a.Plan
	}
	if a.SignInRequired {
		label += " · not signed in"
	} else if a.Error != "" {
		label += " · needs attention"
	}
	summary := t.usage.summary(a.Name)
	if a.SignInRequired {
		summary = "Press l to sign in"
	} else if a.Error != "" {
		summary = "Usage unavailable · → details"
	}
	return rowMarker(selected) + rowText(ansi.Truncate(sanitizeLabel(label), max(width-2, 1), "…"), selected) + "\n  " + dimStyle.Render(wrapPanelText(summary, width, 2))
}

func (t *claudeAccountsTab) mouse(msg tea.MouseMsg, row int) (surfaceResult, tea.Cmd, bool) {
	if t.edit {
		return surfaceResult{}, nil, false
	}
	if _, click := msg.(tea.MouseClickMsg); click && t.confirm != "" {
		t.confirm, t.note = "", ""
		return surfaceResult{}, nil, true
	}
	if wheel, ok := msg.(tea.MouseWheelMsg); ok && t.detail {
		if wheel.Mouse().Button == tea.MouseWheelUp {
			t.scroll.move(-wheelStep)
		} else {
			t.scroll.move(wheelStep)
		}
		return surfaceResult{}, nil, true
	}
	if t.detail {
		return surfaceResult{}, nil, false
	}
	clicked, took := t.listMouse(msg, row, 0, t.rows)
	if clicked {
		return surfaceResult{}, t.activate(), true
	}
	return surfaceResult{}, nil, took
}
