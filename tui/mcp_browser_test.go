package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestMCPBrowserFitsTerminal(t *testing.T) {
	tools := make([]MCPToolInfo, 8)
	for i := range tools {
		tools[i] = MCPToolInfo{
			Name:        fmt.Sprintf("tool_%d", i),
			FullName:    fmt.Sprintf("mcp__s__tool_%d", i),
			Description: "a long description that should wrap across a narrow terminal window without overflowing the width",
		}
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mcpServers: []MCPServerInfo{{Name: "s", Connected: true, Tools: tools}}}})
	m = sizedFS(t, m, 40, 12)
	m.mcp.servers = m.agent.MCPServers()
	m.state = stateMCPSelect

	// In every depth, the full view must fit the terminal: no wrapped lines
	// (width) and no overflow (height) — both cause ghost frames on resize.
	for _, depth := range []int{0, 1, 2, 3} {
		m.mcp.depth = depth
		out := m.View().Content
		lines := strings.Split(out, "\n")
		if len(lines) > 12 {
			t.Errorf("depth %d: view height %d exceeds terminal height 12", depth, len(lines))
		}
		for _, ln := range lines {
			if w := lipgloss.Width(ln); w > 40 {
				t.Errorf("depth %d: line exceeds width 40: %q (%d)", depth, ln, w)
			}
		}
	}
}

// TestMCPBrowserHasPanelSeparator asserts the /mcp footer leads with the same
// accent rule as the other pickers, so the panels read consistently.
func TestMCPBrowserHasPanelSeparator(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mcpServers: []MCPServerInfo{{Name: "s", Connected: true}}}})
	m = sizedFS(t, m, 80, 24)
	m.mcp.servers = m.agent.MCPServers()
	m.state = stateMCPSelect
	m.relayout() // refresh the cached footer for the new state, as Update would

	// The accent rule is a contiguous run of ━; matching the glyphs (not the exact
	// styled string) is robust to the view's per-line ANSI re-truncation.
	if !strings.Contains(m.View().Content, strings.Repeat("━", 40)) {
		t.Errorf("MCP browser footer is missing the panel separator rule")
	}
}

func TestMCPBrowserNavigation(t *testing.T) {
	servers := []MCPServerInfo{
		{Name: "alpha", Connected: true, Tools: []MCPToolInfo{
			{
				Name:        "do_x",
				FullName:    "mcp__alpha__do_x",
				Description: "Does x by running a fairly long sentence of explanation that must wrap across multiple lines when the terminal is narrow.",
				Parameters: map[string]any{
					"type":       "object",
					"properties": map[string]any{"q": map[string]any{"type": "string", "description": "the query"}},
					"required":   []any{"q"},
				},
			},
		}},
		{Name: "beta", Err: "boom"},
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mcpServers: servers}})
	m.width = 100 // width-aware views need a known terminal width (normally set by WindowSizeMsg)
	m.mcp.servers = servers
	m.state = stateMCPSelect

	step := func(k rune) {
		mm, _ := m.handleMCPSelectKey(tea.KeyPressMsg{Code: k})
		m = mm.(FSModel)
	}

	// Depth 0: server list shows both servers and beta's failure.
	if v := m.mcp.view(m.lineW()); !strings.Contains(v, "alpha") || !strings.Contains(v, "beta") || !strings.Contains(v, "boom") {
		t.Fatalf("server list view wrong:\n%s", v)
	}

	// Enter alpha -> server detail with status, config, and an action menu.
	step(tea.KeyEnter)
	if m.mcp.depth != 1 {
		t.Fatalf("expected depth 1 (detail), got %d", m.mcp.depth)
	}
	for _, want := range []string{"alpha MCP Server", "Status:", "View tools", "Reconnect", "Disable"} {
		if v := m.mcp.view(m.lineW()); !strings.Contains(v, want) {
			t.Fatalf("detail view missing %q:\n%s", want, v)
		}
	}

	// "View tools" (cursor 0) -> tool list.
	step(tea.KeyEnter)
	if m.mcp.depth != 2 {
		t.Fatalf("expected depth 2 (tools), got %d", m.mcp.depth)
	}
	if v := m.mcp.view(m.lineW()); !strings.Contains(v, "do_x") {
		t.Fatalf("tool list missing tool:\n%s", v)
	}

	// Enter tool -> detail with full name, description, and parameters.
	step(tea.KeyEnter)
	if m.mcp.depth != 3 {
		t.Fatalf("expected depth 3 (tool detail), got %d", m.mcp.depth)
	}
	v := m.mcp.view(m.lineW())
	for _, want := range []string{"mcp__alpha__do_x", "Does x by running", "wrap across multiple lines", "q", "the query"} {
		if !strings.Contains(v, want) {
			t.Errorf("tool detail missing %q:\n%s", want, v)
		}
	}

	// Resize narrower: the wrapped detail must reflow so no line exceeds the new width.
	m.width = 44
	for ln := range strings.SplitSeq(m.mcp.view(m.lineW()), "\n") {
		if w := lipgloss.Width(ln); w > m.lineW() {
			t.Errorf("line exceeds width %d after resize: %q (%d wide)", m.lineW(), ln, w)
		}
	}
	// And the description is still fully present (wrapped, not truncated).
	if !strings.Contains(stripSpaces(m.mcp.view(m.lineW())), stripSpaces("wrap across multiple lines when the terminal is narrow")) {
		t.Errorf("description should remain complete after wrapping:\n%s", m.mcp.view(m.lineW()))
	}

	// esc unwinds 3 -> 2 -> 1 -> 0, then closes.
	for wantDepth := 2; wantDepth >= 0; wantDepth-- {
		step(tea.KeyEsc)
		if m.mcp.depth != wantDepth {
			t.Fatalf("expected depth %d after esc, got %d", wantDepth, m.mcp.depth)
		}
	}
	step(tea.KeyEsc)
	if m.state != stateReady {
		t.Fatalf("expected stateReady after final esc, got %v", m.state)
	}
}

func TestMCPBrowserFailedServerDetail(t *testing.T) {
	servers := []MCPServerInfo{
		{Name: "alpha", Connected: true, Tools: []MCPToolInfo{{Name: "x", FullName: "mcp__alpha__x"}}},
		{Name: "broken", Err: "connect: dial tcp: connection refused"},
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mcpServers: servers}})
	m.width = 100
	m.mcp.servers = servers
	m.state = stateMCPSelect

	// The server list shows only the short root cause.
	if v := m.mcp.view(m.lineW()); !strings.Contains(v, "connection refused") {
		t.Fatalf("server list should show short error:\n%s", v)
	}

	// Move to the failed server and open it.
	mm, _ := m.handleMCPSelectKey(tea.KeyPressMsg{Code: tea.KeyDown})
	m = mm.(FSModel)
	mm, _ = m.handleMCPSelectKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mm.(FSModel)
	if m.mcp.depth != 1 {
		t.Fatalf("expected to open failed server (depth 1), got %d", m.mcp.depth)
	}

	// The detail view shows the full error.
	if v := m.mcp.view(m.lineW()); !strings.Contains(v, "connect: dial tcp: connection refused") {
		t.Fatalf("failed-server detail should show the full error:\n%s", v)
	}
}

func TestMCPBrowserActions(t *testing.T) {
	// Each action is exercised from a fresh detail view, since actions
	// optimistically mutate the menu (e.g. Disable swaps in "Enable").
	open := func() (FSModel, *stubAgent) {
		stub := &stubAgent{mcpServers: []MCPServerInfo{
			{Name: "alpha", Connected: true, Tools: []MCPToolInfo{{Name: "x", FullName: "mcp__alpha__x"}}},
		}}
		m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
		m.width = 100
		m.mcp.servers = append([]MCPServerInfo(nil), stub.mcpServers...)
		m.state = stateMCPSelect
		mm, _ := m.handleMCPSelectKey(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = mm.(FSModel)
		if m.mcp.depth != 1 {
			t.Fatalf("expected detail depth 1, got %d", m.mcp.depth)
		}
		return m, stub
	}
	activate := func(m FSModel, cursor int) (FSModel, tea.Cmd) {
		m.mcp.actionCursor = cursor // [0]=View tools [1]=Reconnect [2]=Disable for a connected server
		mm, cmd := m.handleMCPSelectKey(tea.KeyPressMsg{Code: tea.KeyEnter})
		return mm.(FSModel), cmd
	}

	// View tools -> tool list.
	if m, _ := open(); true {
		m, _ = activate(m, 0)
		if m.mcp.depth != 2 {
			t.Errorf("View tools should go to depth 2, got %d", m.mcp.depth)
		}
	}

	// Reconnect -> optimistic connecting + ReconnectMCPServer call.
	if m, stub := open(); true {
		m, cmd := activate(m, 1)
		if s := m.mcp.current(); s == nil || !s.Connecting {
			t.Error("Reconnect should optimistically show connecting")
		}
		if cmd == nil {
			t.Fatal("Reconnect should return a command")
		}
		cmd()
		if len(stub.reconnected) != 1 || stub.reconnected[0] != "alpha" {
			t.Errorf("Reconnect should call ReconnectMCPServer(alpha); got %v", stub.reconnected)
		}
	}

	// Disable -> optimistic disabled + SetMCPServerEnabled(false) call.
	if m, stub := open(); true {
		m, cmd := activate(m, 2)
		if s := m.mcp.current(); s == nil || !s.Disabled {
			t.Error("Disable should optimistically show disabled")
		}
		if cmd == nil {
			t.Fatal("Disable should return a command")
		}
		if _, ok := cmd().(mcpRefreshMsg); !ok {
			t.Error("Disable command should yield an mcpRefreshMsg")
		}
		if v, ok := stub.enabled["alpha"]; !ok || v {
			t.Errorf("Disable should call SetMCPServerEnabled(alpha,false); got %v", stub.enabled)
		}
	}
}

func TestFSMCPBrowser(t *testing.T) {
	servers := []MCPServerInfo{
		{Name: "alpha", Connected: true, Tools: []MCPToolInfo{{Name: "do_x", FullName: "mcp__alpha__do_x"}}},
		{Name: "beta", Err: "boom"},
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", mcpServers: servers}})
	m = sizedFS(t, m, 80, 24)

	// /mcp opens the interactive browser instead of the plain-text handler.
	mm, _ := m.submitMessage("/mcp")
	m = mm.(FSModel)
	if m.state != stateMCPSelect {
		t.Fatalf("expected stateMCPSelect after /mcp, got %v", m.state)
	}
	m.relayout() // Update does this after every message; the test called submitMessage directly
	v := m.View().Content
	if !strings.Contains(v, "alpha") || !strings.Contains(v, "beta") || !strings.Contains(v, "boom") {
		t.Fatalf("fullscreen browser missing servers:\n%s", v)
	}

	// Enter drills into the server detail, esc unwinds, final esc closes.
	mm, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mm.(FSModel)
	if m.mcp.depth != 1 {
		t.Fatalf("expected depth 1 after enter, got %d", m.mcp.depth)
	}
	mm, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = mm.(FSModel)
	if m.mcp.depth != 0 || m.state != stateMCPSelect {
		t.Fatalf("expected depth 0 still browsing, got depth %d state %v", m.mcp.depth, m.state)
	}
	mm, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = mm.(FSModel)
	if m.state != stateReady {
		t.Fatalf("expected stateReady after final esc, got %v", m.state)
	}
}

// A healthy MCP connection is silent (status lives in /mcp, ecosystem parity);
// only a failed server announces itself.
func TestFSMCPStatusNotice(t *testing.T) {
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}})
	m = sizedFS(t, m, 80, 24)
	mm, _ := m.Update(MCPStatusMsg{Server: "alpha", ToolCount: 3})
	m = mm.(FSModel)
	if v := m.View().Content; strings.Contains(v, "alpha") {
		t.Fatalf("successful connect printed a notice:\n%s", v)
	}
	mm, _ = m.Update(MCPStatusMsg{Server: "beta", Err: errors.New("boom")})
	m = mm.(FSModel)
	if v := m.View().Content; !strings.Contains(v, "MCP beta failed") {
		t.Fatalf("failure notice missing from transcript:\n%s", v)
	}
}

func TestMCPPromptCommandDispatch(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", promptText: "Review PR 456"}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub})
	m = sizedFS(t, m, 80, 24)

	// Connecting a server merges its prompts into the palette.
	stub.mcpPromptCmds = []SlashCommandInfo{{Name: "mcp__github__pr_review", Usage: "/mcp__github__pr_review <pr>", Description: "Review a PR"}}
	mm, _ := m.Update(MCPStatusMsg{Server: "github", ToolCount: 1, PromptCount: 1})
	m = mm.(FSModel)
	found := false
	for _, c := range m.commands {
		if c.Name == "mcp__github__pr_review" {
			found = true
		}
	}
	if !found {
		t.Fatalf("prompt command not merged into palette: %+v", m.commands)
	}

	// Submitting the command resolves it asynchronously, then runs it as a turn.
	mm, cmd := m.submitMessage("/mcp__github__pr_review 456")
	m = mm.(FSModel)
	if m.state != stateLoadingPrompt {
		t.Fatalf("expected stateLoadingPrompt, got %v", m.state)
	}
	if cmd == nil {
		t.Fatal("expected a resolve command")
	}
	msg := findMsg[mcpPromptResultMsg](t, cmd())
	if msg.err != nil || msg.prompt != "Review PR 456" || msg.echo != "/mcp__github__pr_review 456" {
		t.Fatalf("unexpected resolve result: %+v", msg)
	}
	if len(stub.promptResolved) != 1 || stub.promptResolved[0] != "mcp__github__pr_review|456" {
		t.Fatalf("agent not invoked correctly: %v", stub.promptResolved)
	}
	mm, _ = m.Update(msg)
	m = mm.(FSModel)
	if m.state != stateStreaming {
		t.Fatalf("expected turn to start after resolve, got state %v", m.state)
	}

	// A failed resolution returns to ready with an error notice.
	m.state = stateLoadingPrompt
	m.cur().cancelTurn = nil
	mm, _ = m.Update(mcpPromptResultMsg{err: errors.New("boom"), gen: m.mcpPromptGen})
	m = mm.(FSModel)
	if m.state != stateReady {
		t.Fatalf("expected stateReady after error, got %v", m.state)
	}
	if v := m.View().Content; !strings.Contains(v, "boom") {
		t.Fatalf("error notice missing:\n%s", v)
	}
}

// findMsg unwraps a possibly-batched tea.Msg looking for type T.
func findMsg[T any](t *testing.T, msg tea.Msg) T {
	t.Helper()
	if m, ok := msg.(T); ok {
		return m
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			if c == nil {
				continue
			}
			if m, ok := c().(T); ok {
				return m
			}
		}
	}
	var zero T
	t.Fatalf("message of type %T does not contain %T", msg, zero)
	return zero
}

// stripSpaces removes ANSI styling and all whitespace so wrapped, styled text can
// be compared to the original (lipgloss re-emits SGR codes per wrapped line).
func stripSpaces(s string) string {
	return strings.Join(strings.Fields(ansi.Strip(s)), "")
}
