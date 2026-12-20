package tui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

type accountTestAgent struct {
	stubAgent
	account string
	// held keeps a selection pending, as the daemon holds one for the running turn's end.
	held          bool
	accounts      []serverapi.ClaudeAccount
	err           error
	selections    []string
	logins        []string
	removals      []string
	nameRequests  int
	nameError     error
	usageRequests int
	usageRefresh  []bool
}

func claudeUsageTestNow() time.Time { return time.Date(2026, 10, 28, 20, 0, 0, 0, time.UTC) }

func (s *accountTestAgent) ClaudeAccount() string { return s.account }
func (s *accountTestAgent) ClaudeAccountNames(ctx context.Context) ([]string, error) {
	s.nameRequests++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.nameError != nil {
		return nil, s.nameError
	}
	var names []string
	for _, account := range s.accounts {
		names = append(names, account.Name)
	}
	return names, nil
}
func (s *accountTestAgent) ClaudeAccounts(ctx context.Context, refresh bool) ([]serverapi.ClaudeAccount, error) {
	s.usageRequests++
	s.usageRefresh = append(s.usageRefresh, refresh)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return slices.Clone(s.accounts), s.err
}
func (s *accountTestAgent) SelectClaudeAccount(_ context.Context, name string) error {
	s.selections = append(s.selections, name)
	if s.err == nil && !s.held {
		s.account = name
	}
	return s.err
}
func (s *accountTestAgent) ClaudeLoginCommand(name string) (*exec.Cmd, func(), error) {
	s.logins = append(s.logins, name)
	return nil, nil, errors.New("fixture login unavailable")
}
func (s *accountTestAgent) RemoveClaudeAccount(_ context.Context, name string) error {
	s.removals = append(s.removals, name)
	if s.err == nil {
		s.accounts = slices.DeleteFunc(s.accounts, func(a serverapi.ClaudeAccount) bool { return a.Name == name })
	}
	return s.err
}
func accountFixture() *accountTestAgent {
	return &accountTestAgent{mode: "accept-edits", account: "default", accounts: []serverapi.ClaudeAccount{
		{Name: "default", Email: "person@example.test", Plan: "max", FiveHourUsedPercent: new(30.0), WeeklyUsedPercent: new(99.0), FiveHourResetsAt: new(time.Date(2026, 10, 29, 2, 0, 0, 0, time.UTC)), WeeklyResetsAt: new(time.Date(2026, 10, 30, 17, 0, 0, 0, time.UTC)), Usage: "5-hour limit\n30% used\n\nWeekly limit\n99% used\nResets Oct 30, 2026 at 12:00 PM CDT"},
		{Name: "work", Email: "person@work.example", Plan: "max", FiveHourUsedPercent: new(2.0), WeeklyUsedPercent: new(20.0), FiveHourResetsAt: new(time.Date(2026, 10, 29, 2, 0, 0, 0, time.UTC)), WeeklyResetsAt: new(time.Date(2026, 10, 30, 17, 0, 0, 0, time.UTC)), Usage: "5-hour limit\n2% used\n\nWeekly limit\n20% used\nResets Oct 30, 2026 at 12:00 PM CDT"},
	}}
}
func landAccountCommands(t *testing.T, m FSModel, cmd tea.Cmd) FSModel {
	t.Helper()
	messages := collectCmdMsgs(cmd)
	for i := 0; i < len(messages); i++ {
		switch messages[i].(type) {
		case claudeAccountsMsg, claudeAccountSelectedMsg, claudeAccountRemovedMsg, claudeAccountNamesMsg, claudeAccountUsageMsg, noticeMsg, claudeUseFailedMsg:
			next, follow := m.Update(messages[i])
			m = next.(FSModel)
			messages = append(messages, collectCmdMsgs(follow)...)
		}
	}
	return m
}
func accountModel(t *testing.T, width int) (FSModel, *accountTestAgent) {
	t.Helper()
	agent := accountFixture()
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Banner: Banner{Note: "piko"}}), width, 24)
	m.claudeUsageCache().now = claudeUsageTestNow
	m.composer.textarea.SetValue("/claude-code")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	return landAccountCommands(t, next.(FSModel), cmd), agent
}
func TestClaudeAccountPanelSelectsWithoutChatAndShowsUsage(t *testing.T) {
	m, agent := accountModel(t, 80)
	panel := requireSurface[*claudeAccountsSurface](t, m)
	before := len(m.cur().items)
	if text := ansi.Strip(m.View().Content); !strings.Contains(text, "week 99%,") || !strings.Contains(text, "week 20%,") {
		t.Fatalf("account usage missing:\n%s", text)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	if !panel.tabs[0].(*claudeAccountsTab).detail || !strings.Contains(ansi.Strip(m.View().Content), "Resets Oct 30") {
		t.Fatal("could not open account reset details")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if agent.account != "work" || m.host.owner() != nil || !m.composer.textarea.Focused() {
		t.Fatalf("enter did not switch to work and close the panel: account=%s", agent.account)
	}
	if len(m.cur().items) != before {
		t.Fatalf("selecting an account wrote to the transcript itself: %d items, want %d", len(m.cur().items), before)
	}
}
func TestClaudeAccountPanelCanRetryErrorsAndNameAnAccount(t *testing.T) {
	m, agent := accountModel(t, 40)
	panel := requireSurface[*claudeAccountsSurface](t, m)
	tab := panel.tabs[0].(*claudeAccountsTab)
	agent.err = errors.New("account status unavailable")
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if !strings.Contains(ansi.Strip(m.View().Content), "unavailable") {
		t.Fatal("refresh error was hidden")
	}
	agent.err = nil
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = landAccountCommands(t, next.(FSModel), cmd)
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'a', Text: "a"})
	if !tab.edit {
		t.Fatal("add did not open account name entry")
	}
	tab.name.SetValue("work")
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(tab.note, "fixture login unavailable") {
		t.Fatal("login failure was not shown")
	}
	for line := range strings.SplitSeq(ansi.Strip(m.View().Content), "\n") {
		if lipgloss.Width(line) > 40 {
			t.Fatal("panel overflowed the narrow terminal")
		}
	}
}
func TestGoldenClaudeAccounts(t *testing.T)       { m, _ := accountModel(t, 80); snapshot(t, m) }
func TestGoldenClaudeAccountsNarrow(t *testing.T) { m, _ := accountModel(t, 40); snapshot(t, m) }

func signedOutAccountModel(t *testing.T, width int) (FSModel, *accountTestAgent) {
	t.Helper()
	m, agent := accountModel(t, width)
	agent.accounts[1] = serverapi.ClaudeAccount{Name: "giraffesyo@pw", SignInRequired: true, Error: "Claude Code is not signed in; use /claude-code to sign in: exit status 1"}
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = landAccountCommands(t, next.(FSModel), cmd)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	return m, agent
}

func TestGoldenClaudeAccountSignedOut(t *testing.T) {
	m, _ := signedOutAccountModel(t, 80)
	snapshot(t, m)
}
func TestGoldenClaudeAccountSignedOutNarrow(t *testing.T) {
	m, _ := signedOutAccountModel(t, 40)
	snapshot(t, m)
}

func TestClaudeSignedOutAccountShowsPanelSignInAction(t *testing.T) {
	for _, width := range []int{80, 40} {
		m, agent := signedOutAccountModel(t, width)
		text := ansi.Strip(m.View().Content)
		if !strings.Contains(text, "Press l to sign in") || strings.Contains(text, "needs attention") {
			t.Fatalf("missing sign-in action:\n%s", text)
		}
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
		if len(agent.selections) != 0 || !strings.Contains(ansi.Strip(m.View().Content), "Press l to sign in") {
			t.Fatal("selecting a signed-out account attempted to use it instead of showing the sign-in action")
		}
		panel := requireSurface[*claudeAccountsSurface](t, m)
		tab := panel.tabs[0].(*claudeAccountsTab)
		next, cmd := m.Update(claudeAccountSelectedMsg{from: tab, name: "giraffesyo@pw", err: errors.New("unexpected error occurred: Claude Code is not signed in")})
		m = landAccountCommands(t, next.(FSModel), cmd)
		if text := ansi.Strip(m.View().Content); strings.Contains(text, "unexpected error") || !strings.Contains(text, "Press l to sign in") {
			t.Fatalf("failed post-login selection did not show the sign-in action:\n%s", text)
		}
		m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
		text = ansi.Strip(m.View().Content)
		if !strings.Contains(text, "Press l to sign in") || strings.Contains(text, "use /claude-code") || strings.Contains(text, "exit status") {
			t.Fatalf("details showed the command-line authentication error:\n%s", text)
		}
		m = fsKey(t, m, tea.KeyPressMsg{Code: 'l', Text: "l"})
		if len(agent.logins) != 1 || agent.logins[0] != "giraffesyo@pw" {
			t.Fatal("the advertised sign-in key did not start login for this account")
		}
		if !strings.Contains(ansi.Strip(m.View().Content), "fixture login unavailable") {
			t.Fatal("login launch failure was hidden in the details view")
		}
	}
}

type combinedTestModels struct {
	stubModels
	failure bool
}

func (*combinedTestModels) UsesUnifiedModelPicker() bool { return true }
func (*combinedTestModels) HasLocalModels() bool         { return true }
func (s *combinedTestModels) LocalModels(context.Context, bool) ([]parallelworks.ModelEntry, error) {
	if s.failure {
		return nil, errors.New("sign in required")
	}
	return []parallelworks.ModelEntry{{ID: "claude-code/haiku", ToolCallingMode: "native"}}, nil
}
func TestCombinedPickerKeepsPlatformUsableWhileClaudeLoadsOrFails(t *testing.T) {
	for _, failure := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"o:p/platform","tool_calling_mode":"native"}]}`))
		}))
		defer server.Close()
		svc := &combinedTestModels{model: "claude-code/haiku", failure: failure}
		p := newModelPickerSurface(t.Context(), parallelworks.NewClient(server.URL), svc, sessionModel, false)
		cmd := p.start(&modelCatalog{})
		batch := cmd().(tea.BatchMsg)
		sources := batch[1]().(tea.BatchMsg)
		p.update(sources[0]())
		if p.loading() || len(p.models) != 1 || p.models[0].ID != "o:p/platform" {
			t.Fatalf("platform waited for Claude: %+v", p.models)
		}
		p.update(sources[1]())
		if failure {
			if len(p.models) != 1 || len(p.notes) == 0 {
				t.Fatal("Claude failure removed platform choices")
			}
		} else if len(p.models) != 2 {
			t.Fatal("catalogs were not combined")
		}
		p.cursor = 0
		for i, m := range p.models {
			if m.ID == "o:p/platform" {
				p.cursor = i
			}
		}
		p.pick()
		if svc.model != "o:p/platform" || svc.savedModel != "o:p/platform" {
			t.Fatal("cross-backend pick did not change the current model")
		}
	}
}
func TestCombinedPickerIgnoresRefreshResultsFromOlderGeneration(t *testing.T) {
	svc := &combinedTestModels{model: "o:p/platform"}
	p := newModelPickerSurface(t.Context(), nil, svc, sessionModel, false)
	p.refresh()
	gen := p.gen
	p.refresh()
	p.update(pickerCatalogMsg{from: p, gen: gen, models: []parallelworks.ModelEntry{{ID: "stale:model/old"}}})
	if len(p.models) != 0 || p.sources != 2 {
		t.Fatal("stale catalog replaced the current request")
	}
	p.closed()
}

func TestBackendPickerKeepsConversationAndComposer(t *testing.T) {
	agent := &stubAgent{model: "o:p/platform", mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent}), 80, 24)
	m.cur().items = append(m.cur().items, &userItem{text: "old task marker"})
	m.composer.textarea.SetValue("pending prompt")
	p := newModelPickerSurface(t.Context(), nil, agent, sessionModel, false)
	p.models = []parallelworks.ModelEntry{{ID: "claude-code/haiku", ToolCallingMode: "native"}}
	m.openSurface(p)
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if agent.setModel != "claude-code/haiku" || !strings.Contains(rootTranscriptText(m), "old task marker") || m.composer.value() != "pending prompt" {
		t.Fatal("model switch replaced the conversation or composer")
	}
}

func goldenCombinedPicker(t *testing.T, width int) FSModel {
	t.Helper()
	m := sizedFS(t, goldenFS(t), width, 24)
	svc := &combinedTestModels{model: "person:platform/gpt-5.2"}
	p := newModelPickerSurface(t.Context(), nil, svc, sessionModel, false)
	p.gen = 1
	p.sources = 2
	p.update(pickerCatalogMsg{from: p, gen: 1, models: []parallelworks.ModelEntry{{ID: "person:platform/gpt-5.2", Name: new("GPT-5.2"), OwnedBy: "Platform", ToolCallingMode: "native"}}})
	p.update(pickerCatalogMsg{from: p, gen: 1, claude: true, models: []parallelworks.ModelEntry{{ID: "claude-code/sonnet", Name: new("Sonnet"), OwnedBy: "Claude subscription", ToolCallingMode: "native"}, {ID: "claude-code/haiku", Name: new("Haiku"), OwnedBy: "Claude subscription", ToolCallingMode: "native"}}})
	m.openSurface(p)
	return m
}
func TestGoldenCombinedModels(t *testing.T)       { snapshot(t, goldenCombinedPicker(t, 80)) }
func TestGoldenCombinedModelsNarrow(t *testing.T) { snapshot(t, goldenCombinedPicker(t, 40)) }

func TestClaudeAccountPanelRemovesAnAccountAfterConfirmation(t *testing.T) {
	m, agent := accountModel(t, 80)
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'd', Text: "d"})
	if len(agent.removals) != 0 || !strings.Contains(ansi.Strip(m.View().Content), "default is your own Claude login") {
		t.Fatal("default was offered for removal")
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'n', Text: "n"})
	if len(agent.removals) != 0 {
		t.Fatal("removed an account without confirmation")
	}
	m.mouseClicks = true
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'd', Text: "d"})
	next, cmd := m.Update(tea.MouseClickMsg{Y: screenLineWith(t, m, "default"), Button: tea.MouseLeft})
	m = landAccountCommands(t, next.(FSModel), cmd)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if len(agent.removals) != 0 || len(agent.selections) != 0 {
		t.Fatalf("a click left the removal armed or selected an account: removals=%v selections=%v", agent.removals, agent.selections)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !strings.Contains(ansi.Strip(m.View().Content), "Remove work?") {
		t.Fatal("removal was not confirmed first")
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if !slices.Equal(agent.removals, []string{"work"}) || !strings.Contains(ansi.Strip(m.View().Content), "Removed work") || strings.Contains(ansi.Strip(m.View().Content), "person@work.example") {
		t.Fatalf("removals=%v\n%s", agent.removals, ansi.Strip(m.View().Content))
	}

	agent.err = errors.New("a session on this computer uses Claude account default")
	m.composer.textarea.SetValue("/claude-code remove default")
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAccountCommands(t, next.(FSModel), cmd)
	if len(agent.removals) != 1 {
		t.Fatal("/claude-code remove default reached the daemon")
	}
}

func TestClaudeAccountSwitchLandsAfterThePanelClosed(t *testing.T) {
	m, agent := accountModel(t, 80)
	tab := requireSurface[*claudeAccountsSurface](t, m).tabs[0].(*claudeAccountsTab)
	next, cmd := m.Update(claudeLoginDoneMsg{from: tab, name: "work"})
	m = fsKey(t, next.(FSModel), tea.KeyPressMsg{Code: tea.KeyEscape})
	m = landAccountCommands(t, m, cmd)
	if agent.account != "work" || m.host.owner() != nil {
		t.Fatalf("a switch that landed after Esc closed the panel: account=%s, panel open=%v", agent.account, m.host.owner() != nil)
	}
}

type movingAccountAgent struct {
	*accountTestAgent
	moves   [][2]string
	moved   []string
	moveErr error
}

func (s *movingAccountAgent) MoveClaudeAccountSessions(_ context.Context, from, to string) ([]string, error) {
	s.moves = append(s.moves, [2]string{from, to})
	return s.moved, s.moveErr
}

func TestClaudeCodeUseAllMovesTheOtherSessionsOnTheAccount(t *testing.T) {
	agent := &movingAccountAgent{accountTestAgent: accountFixture(), moved: []string{"a", "b"}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Banner: Banner{Note: "piko"}}), 80, 24)
	use := func(text string) string {
		t.Helper()
		m.composer.textarea.SetValue(text)
		next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = landAccountCommands(t, next.(FSModel), cmd)
		if m.host.owner() != nil {
			t.Fatalf("%s opened the panel", text)
		}
		return strings.Join(strings.Fields(ansi.Strip(m.View().Content)), " ")
	}

	if view := use("/claude-code use --all work"); !strings.Contains(view, "Moved 2 other sessions to work") {
		t.Fatalf("the move went unreported:\n%s", view)
	}
	if !slices.Equal(agent.selections, []string{"work"}) || !slices.Equal(agent.moves, [][2]string{{"default", "work"}}) {
		t.Fatalf("selections = %v, moves = %v; want this session switched, then the rest moved off default", agent.selections, agent.moves)
	}

	agent.moved, agent.moveErr = nil, errors.New("restart the piko daemon to move sessions between Claude accounts")
	if view := use("/claude-code use default --all"); !strings.Contains(view, "Other sessions stay on work: restart the piko daemon") {
		t.Fatalf("a refused move went unreported:\n%s", view)
	}
	if agent.account != "default" {
		t.Fatalf("account = %s; a refused move undid this session's switch", agent.account)
	}

	use("/claude-code use work")
	if len(agent.moves) != 2 {
		t.Fatalf("moves = %v; use without --all moved other sessions", agent.moves)
	}

	if view := use("/claude-code use --all work"); strings.Contains(view, "No other session uses work") || len(agent.moves) != 2 {
		t.Fatalf("moves = %v; --all onto the account this session is on moved or reported a move:\n%s", agent.moves, view)
	}
}

func TestClaudeCodeUseSwitchesWithoutOpeningThePanel(t *testing.T) {
	agent := accountFixture()
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: agent, Banner: Banner{Note: "piko"}}), 80, 24)
	m.composer.textarea.SetValue("/claude-code use work")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if next.(FSModel).host.owner() != nil {
		t.Fatal("/claude-code use <name> opened the panel")
	}
	m = landAccountCommands(t, next.(FSModel), cmd)
	if !slices.Equal(agent.selections, []string{"work"}) || m.host.owner() != nil {
		t.Fatalf("selections = %v, panel open = %v", agent.selections, m.host.owner() != nil)
	}

	agent.err = errors.New("Claude Code is not signed in to work")
	m.composer.textarea.SetValue("/claude-code use work")
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = landAccountCommands(t, next.(FSModel), cmd)
	panel, ok := m.host.owner().(*claudeAccountsSurface)
	if !ok {
		t.Fatal("a refused switch should open the panel on that account, one key from signing in")
	}
	tab := panel.tabs[0].(*claudeAccountsTab)
	onWork := tab.focusAccount == "work" || (tab.cursor < len(tab.accounts) && tab.accounts[tab.cursor].Name == "work")
	if !onWork || !strings.Contains(ansi.Strip(m.View().Content), "Claude Code is not signed in to work") {
		t.Fatalf("cursor = %d, focus = %q; the panel should say why on the account typed", tab.cursor, tab.focusAccount)
	}
}
