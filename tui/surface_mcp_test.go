package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// stubMCP hands out copies, as the daemon client does, so optimistic edits stay the surface's.
type stubMCP struct {
	servers     []MCPServerInfo
	reconnected []string
	enabled     map[string]bool
}

func (s *stubMCP) MCPServers() []MCPServerInfo { return slices.Clone(s.servers) }

func (s *stubMCP) ReconnectMCPServer(_ context.Context, name string) {
	s.reconnected = append(s.reconnected, name)
}

func (s *stubMCP) SetMCPServerEnabled(_ context.Context, name string, enabled bool) {
	if s.enabled == nil {
		s.enabled = map[string]bool{}
	}
	s.enabled[name] = enabled
}

func pressMCP(s *mcpSurface, code rune) (surfaceResult, tea.Cmd) {
	return s.update(tea.KeyPressMsg{Code: code})
}

// A wrapped or overflowing line leaves ghost frames on resize, so every depth must fit.
func TestFSMCPSurfaceFitsTerminal(t *testing.T) {
	tools := make([]MCPToolInfo, 8)
	for i := range tools {
		tools[i] = MCPToolInfo{
			Name:        fmt.Sprintf("tool_%d", i),
			FullName:    fmt.Sprintf("mcp__s__tool_%d", i),
			Description: "a long description that should wrap across a narrow terminal window without overflowing the width",
		}
	}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mcpServers: []MCPServerInfo{{Name: "s", Connected: true, Tools: tools}}}})
	m = submitFS(t, sizedFS(t, m, 40, 12), "/mcp")
	s := requireSurface[*mcpSurface](t, m)
	for _, depth := range []int{0, 1, 2, 3} {
		s.depth = depth
		m.relayout()
		lines := strings.Split(m.View().Content, "\n")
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

func TestMCPSurfaceNavigation(t *testing.T) {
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
	s := newMCPSurface(t.Context(), &stubMCP{servers: servers})
	w := lineWidth(100)

	// Depth 0: server list shows both servers and beta's failure.
	if v := s.body(w, 40); !strings.Contains(v, "alpha") || !strings.Contains(v, "beta") || !strings.Contains(v, "boom") {
		t.Fatalf("server list view wrong:\n%s", v)
	}

	// Enter alpha -> server detail with status, config, and an action menu.
	pressMCP(s, tea.KeyEnter)
	if s.depth != 1 {
		t.Fatalf("expected depth 1 (detail), got %d", s.depth)
	}
	for _, want := range []string{"alpha MCP Server", "Status:", "View tools", "Reconnect", "Disable"} {
		if v := s.body(w, 40); !strings.Contains(v, want) {
			t.Fatalf("detail view missing %q:\n%s", want, v)
		}
	}

	// "View tools" (cursor 0) -> tool list.
	pressMCP(s, tea.KeyEnter)
	if s.depth != 2 {
		t.Fatalf("expected depth 2 (tools), got %d", s.depth)
	}
	if v := s.body(w, 40); !strings.Contains(v, "do_x") {
		t.Fatalf("tool list missing tool:\n%s", v)
	}

	// Enter tool -> detail with full name, description, and parameters.
	pressMCP(s, tea.KeyEnter)
	if s.depth != 3 {
		t.Fatalf("expected depth 3 (tool detail), got %d", s.depth)
	}
	v := s.body(w, 40)
	for _, want := range []string{"mcp__alpha__do_x", "Does x by running", "wrap across multiple lines", "q", "the query"} {
		if !strings.Contains(v, want) {
			t.Errorf("tool detail missing %q:\n%s", want, v)
		}
	}

	// Narrower, the detail reflows to the width and keeps the whole description.
	w = lineWidth(44)
	for ln := range strings.SplitSeq(s.body(w, 40), "\n") {
		if lw := lipgloss.Width(ln); lw > w {
			t.Errorf("line exceeds width %d after resize: %q (%d wide)", w, ln, lw)
		}
	}
	if !strings.Contains(stripSpaces(s.body(w, 40)), stripSpaces("wrap across multiple lines when the terminal is narrow")) {
		t.Errorf("description should remain complete after wrapping:\n%s", s.body(w, 40))
	}

	// esc unwinds 3 -> 2 -> 1 -> 0, then closes.
	for wantDepth := 2; wantDepth >= 0; wantDepth-- {
		if res, _ := pressMCP(s, tea.KeyEscape); res.close || s.depth != wantDepth {
			t.Fatalf("esc: depth %d close %v, want depth %d still open", s.depth, res.close, wantDepth)
		}
	}
	if res, _ := pressMCP(s, tea.KeyEscape); !res.close {
		t.Fatal("esc at the server list should close the browser")
	}
}

func TestMCPSurfaceFailedServerDetail(t *testing.T) {
	s := newMCPSurface(t.Context(), &stubMCP{servers: []MCPServerInfo{
		{Name: "alpha", Connected: true, Tools: []MCPToolInfo{{Name: "x", FullName: "mcp__alpha__x"}}},
		{Name: "broken", Err: "connect: dial tcp: connection refused"},
	}})
	w := lineWidth(100)

	// The server list shows only the short root cause.
	if v := s.body(w, 40); !strings.Contains(v, "connection refused") || strings.Contains(v, "dial tcp") {
		t.Fatalf("server list should show only the short error:\n%s", v)
	}

	pressMCP(s, tea.KeyDown)
	pressMCP(s, tea.KeyEnter)
	if s.depth != 1 {
		t.Fatalf("expected to open failed server (depth 1), got %d", s.depth)
	}
	if v := s.body(w, 40); !strings.Contains(v, "connect: dial tcp: connection refused") {
		t.Fatalf("failed-server detail should show the full error:\n%s", v)
	}
}

func TestMCPSurfaceActions(t *testing.T) {
	// A fresh detail view each time: actions change the menu (Disable swaps in "Enable").
	open := func() (*mcpSurface, *stubMCP) {
		stub := &stubMCP{servers: []MCPServerInfo{
			{Name: "alpha", Connected: true, Tools: []MCPToolInfo{{Name: "x", FullName: "mcp__alpha__x"}}},
		}}
		s := newMCPSurface(t.Context(), stub)
		pressMCP(s, tea.KeyEnter)
		if s.depth != 1 {
			t.Fatalf("expected detail depth 1, got %d", s.depth)
		}
		return s, stub
	}
	activate := func(s *mcpSurface, cursor int) tea.Cmd {
		s.actionCursor = cursor // [0]=View tools [1]=Reconnect [2]=Disable for a connected server
		_, cmd := pressMCP(s, tea.KeyEnter)
		return cmd
	}

	t.Run("view tools", func(t *testing.T) {
		s, _ := open()
		activate(s, 0)
		if s.depth != 2 {
			t.Errorf("View tools should go to depth 2, got %d", s.depth)
		}
	})

	t.Run("reconnect", func(t *testing.T) {
		s, stub := open()
		cmd := activate(s, 1)
		if c := s.current(); c == nil || !c.Connecting {
			t.Error("Reconnect should optimistically show connecting")
		}
		if cmd == nil {
			t.Fatal("Reconnect should return a command")
		}
		cmd()
		if len(stub.reconnected) != 1 || stub.reconnected[0] != "alpha" {
			t.Errorf("Reconnect should call ReconnectMCPServer(alpha); got %v", stub.reconnected)
		}
	})

	t.Run("disable", func(t *testing.T) {
		s, stub := open()
		cmd := activate(s, 2)
		if c := s.current(); c == nil || !c.Disabled {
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
	})
}

// The browser pages the transcript behind it rather than its own list.
func TestMCPSurfaceLeavesPageKeysToTheTranscript(t *testing.T) {
	s := newMCPSurface(t.Context(), &stubMCP{servers: []MCPServerInfo{{Name: "alpha", Connected: true}}})
	for _, code := range []rune{tea.KeyPgUp, tea.KeyPgDown} {
		key := tea.KeyPressMsg{Code: code}
		if res, _ := s.update(key); res.page != key.String() || res.close {
			t.Errorf("%s: result %+v, want a page intent", key, res)
		}
	}
}

// An action's result, or a server finishing its connect, re-reads the servers.
func TestMCPSurfaceRefreshes(t *testing.T) {
	stub := &stubMCP{servers: []MCPServerInfo{{Name: "alpha", Connecting: true}}}
	s := newMCPSurface(t.Context(), stub)
	for _, msg := range []tea.Msg{mcpRefreshMsg{}, MCPStatusMsg{Server: "alpha", ToolCount: 2}} {
		stub.servers = []MCPServerInfo{{Name: "alpha", Connected: true}}
		s.servers = nil
		s.update(msg)
		if len(s.servers) != 1 || !s.servers[0].Connected {
			t.Errorf("%T left servers %+v, want alpha connected", msg, s.servers)
		}
	}
}

// The root forwards an action's result to the open browser through the host.
func TestFSMCPSurfaceRefreshesThroughTheHost(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", mcpServers: []MCPServerInfo{{Name: "alpha", Connecting: true}}}
	m := submitFS(t, sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24), "/mcp")
	stub.mcpServers = []MCPServerInfo{{Name: "alpha", Connected: true}}
	next, _ := m.Update(mcpRefreshMsg{})
	if s := requireSurface[*mcpSurface](t, next.(FSModel)); !s.servers[0].Connected {
		t.Errorf("servers = %+v, want alpha connected after the refresh", s.servers)
	}
}

// A healthy MCP connection is silent, its status in /mcp; only a failed server announces itself.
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

// stripSpaces drops styling and whitespace, since lipgloss re-emits SGR codes per wrapped line.
func stripSpaces(s string) string {
	return strings.Join(strings.Fields(ansi.Strip(s)), "")
}

// mcpTestTools builds n described tools; every third description wraps across several lines.
func mcpTestTools(n int) []MCPToolInfo {
	tools := make([]MCPToolInfo, n)
	for i := range tools {
		desc := "Reads one thing"
		if i%3 == 0 {
			desc = strings.Repeat("A description long enough to wrap across several lines of the browser. ", 3)
		}
		tools[i] = MCPToolInfo{Name: fmt.Sprintf("tool_%d", i), FullName: fmt.Sprintf("mcp__s__tool_%d", i), Description: desc}
	}
	return tools
}

// The frame never outgrows its budget, and nothing is clamped once five rows hold a list's chrome and a row.
func TestMCPSurfaceFitsItsBudgetAtEveryPosition(t *testing.T) {
	servers := make([]MCPServerInfo, 10)
	for i := range servers {
		servers[i] = MCPServerInfo{Name: fmt.Sprintf("server_%d", i), Connected: true, Tools: mcpTestTools(10)}
	}
	for _, tc := range []struct {
		name   string
		enters int
		cursor string
	}{
		{"server list", 0, "> server_"},
		{"tool list", 2, "> tool_"},
		{"tool detail", 3, ""},
	} {
		for maxHeight := 3; maxHeight <= 17; maxHeight++ {
			s := newMCPSurface(t.Context(), &stubMCP{servers: servers})
			for range tc.enters {
				pressMCP(s, tea.KeyEnter)
			}
			for step := range 12 {
				v := ansi.Strip(s.view(80, maxHeight))
				if h := lipgloss.Height(v); h > maxHeight+3 {
					t.Errorf("%s, budget %d, step %d: %d lines, want at most %d:\n%s", tc.name, maxHeight, step, h, maxHeight+3, v)
				}
				if tc.cursor != "" && maxHeight-1 < 5 {
					pressMCP(s, tea.KeyDown)
					continue
				}
				if strings.Contains(v, "resize terminal") {
					t.Errorf("%s, budget %d, step %d: clamped:\n%s", tc.name, maxHeight, step, v)
				}
				if want := fmt.Sprintf("%s%d", tc.cursor, min(step, 9)); tc.cursor != "" && !strings.Contains(v, want) {
					t.Errorf("%s, budget %d, step %d: %q not drawn:\n%s", tc.name, maxHeight, step, want, v)
				}
				pressMCP(s, tea.KeyDown)
			}
		}
	}
}

// ↑/↓ scroll a tall tool detail, each step bringing a new line into view, and stop at either end.
func TestMCPSurfaceToolDetailScrolls(t *testing.T) {
	s := newMCPSurface(t.Context(), &stubMCP{servers: []MCPServerInfo{{Name: "s", Connected: true, Tools: mcpTestTools(1)}}})
	for range 3 {
		pressMCP(s, tea.KeyEnter)
	}
	view := func() string { return ansi.Strip(s.view(80, 8)) }
	top := view()
	if strings.Contains(top, "Description:") || !strings.Contains(top, "  ↓ ") || !strings.Contains(top, "↑/↓ to scroll") {
		t.Fatalf("a tall detail should open at its top with a ↓ marker and the scroll hint:\n%s", top)
	}
	pressMCP(s, tea.KeyDown)
	if v := view(); !strings.Contains(v, "Description:") {
		t.Fatalf("the first ↓ should bring the next line into view:\n%s", v)
	}
	for range 20 {
		pressMCP(s, tea.KeyDown)
	}
	if v := view(); strings.Contains(v, "  ↓ ") || !strings.Contains(v, "(none)") {
		t.Fatalf("scrolling past the end should stop on the last line:\n%s", v)
	}
	for range 20 {
		pressMCP(s, tea.KeyUp)
	}
	if v := view(); v != top {
		t.Fatalf("scrolling past the top should stop on the first line:\n%s", v)
	}
}
