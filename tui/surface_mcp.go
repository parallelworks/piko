package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// MCPServerInfo is one MCP server's state for the /mcp browser.
type MCPServerInfo struct {
	Name       string
	Connected  bool
	Connecting bool // a connect/reconnect is in flight
	Disabled   bool
	Err        string   // failure reason, when not connected
	Transport  string   // "stdio", "http", or "sse"
	Command    string   // stdio command
	Args       []string // stdio args
	URL        string   // http/sse endpoint
	ConfigPath string   // settings file this server is configured in
	Tools      []MCPToolInfo
	Prompts    []MCPPromptInfo
}

// MCPPromptInfo is a prompt an MCP server exposes, runnable as a slash command.
type MCPPromptInfo struct {
	Name        string // short name, e.g. "pr_review"
	FullName    string // command name, e.g. "mcp__github__pr_review"
	Description string
	Args        []string // declared argument names, in order
}

// MCPToolInfo describes one tool exposed by an MCP server.
type MCPToolInfo struct {
	Name        string // short name, e.g. "list_services"
	FullName    string // namespaced, e.g. "mcp__parallelworks-dev__list_services"
	Description string
	Parameters  map[string]any // JSON Schema
}

// mcpRefreshMsg re-reads MCP server state after an action (reconnect/disable).
type mcpRefreshMsg struct{}

func mcpReconnectCmd(ctx context.Context, svc MCPService, name string) tea.Cmd {
	return func() tea.Msg {
		svc.ReconnectMCPServer(ctx, name)
		return mcpRefreshMsg{}
	}
}

func mcpSetEnabledCmd(ctx context.Context, svc MCPService, name string, enabled bool) tea.Cmd {
	return func() tea.Msg {
		svc.SetMCPServerEnabled(ctx, name, enabled)
		return mcpRefreshMsg{}
	}
}

// mcpStatusNotice announces only failures; healthy servers show in /mcp.
func mcpStatusNotice(msg MCPStatusMsg) string {
	return "  " + warnStyle.Render("✗ MCP "+msg.Server+" failed") + dimStyle.Render(" — run /mcp for details")
}

// mcpPromptResultMsg carries a rendered MCP prompt; from drops a cancelled fetch's late result.
type mcpPromptResultMsg struct {
	from   *mcpPromptSpinner
	echo   string // the /command invocation to echo as the user message
	prompt string
	err    error
}

// fetchMCPPromptCmd renders /name args through the server's prompts/get, off the UI goroutine.
func fetchMCPPromptCmd(ctx context.Context, agent AgentRunner, name, args string, from *mcpPromptSpinner) tea.Cmd {
	return func() tea.Msg {
		echo := "/" + name
		if args != "" {
			echo += " " + args
		}
		prompt, err := agent.ResolveMCPPrompt(ctx, name, args)
		return mcpPromptResultMsg{from: from, echo: echo, prompt: prompt, err: err}
	}
}

// confirmToolLabel names the tool behind a confirm, which Bash, file and MCP tools all share.
func confirmToolLabel(command, reason string) string {
	if strings.HasPrefix(command, "mcp__") {
		tool, _, _ := strings.Cut(command, " ")
		return tool
	}
	if tool, _, ok := serverapi.SplitFileConfirm(command, reason); ok {
		return tool
	}
	return "Bash"
}

// mcpSurface is the /mcp browser; depths 0-3 are the servers, a server, its tools and a tool.
type mcpSurface struct {
	ctx          context.Context
	svc          MCPService
	servers      []MCPServerInfo
	serverCursor int
	actionCursor int
	tools        picker
	detail       lineScroll
	depth        int
}

func newMCPSurface(ctx context.Context, svc MCPService) *mcpSurface {
	return &mcpSurface{ctx: ctx, svc: svc, servers: svc.MCPServers()}
}

func (*mcpSurface) id() string { return "mcp" }

func (*mcpSurface) bindings() []key.Binding { return browserKeys.all() }

func (b *mcpSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return b.handleKey(msg)
	case mcpRefreshMsg, MCPStatusMsg:
		b.refresh()
	}
	return surfaceResult{}, nil
}

// refresh re-reads server state after an action and clamps the cursors.
func (b *mcpSurface) refresh() {
	b.servers = b.svc.MCPServers()
	if b.serverCursor >= len(b.servers) {
		b.serverCursor = max(0, len(b.servers)-1)
	}
	if s := b.current(); s != nil {
		if n := len(b.actions(s)); b.actionCursor >= n {
			b.actionCursor = max(0, n-1)
		}
		if b.tools.cursor >= len(s.Tools) {
			b.tools.cursor = max(0, len(s.Tools)-1)
		}
	}
}

func (b *mcpSurface) handleKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, browserKeys.page):
		return surfaceResult{page: msg.String()}, nil
	case key.Matches(msg, browserKeys.back):
		if b.depth > 0 {
			b.depth--
			return surfaceResult{}, nil
		}
		return surfaceResult{close: true}, nil
	case key.Matches(msg, browserKeys.close):
		return surfaceResult{close: true}, nil
	case key.Matches(msg, browserKeys.up):
		switch b.depth {
		case 0:
			if b.serverCursor > 0 {
				b.serverCursor--
			}
		case 1:
			if b.actionCursor > 0 {
				b.actionCursor--
			}
		case 2:
			if b.tools.cursor > 0 {
				b.tools.cursor--
			}
		case 3:
			b.detail.move(-1)
		}
	case key.Matches(msg, browserKeys.down):
		switch b.depth {
		case 0:
			if b.serverCursor < len(b.servers)-1 {
				b.serverCursor++
			}
		case 1:
			if s := b.current(); s != nil && b.actionCursor < len(b.actions(s))-1 {
				b.actionCursor++
			}
		case 2:
			if b.tools.cursor < len(b.currentTools())-1 {
				b.tools.cursor++
			}
		case 3:
			b.detail.move(1)
		}
	case key.Matches(msg, browserKeys.open):
		switch b.depth {
		case 0:
			b.actionCursor = 0
			b.depth = 1
		case 1:
			return surfaceResult{}, b.activateAction()
		case 2:
			if len(b.currentTools()) > 0 {
				b.detail = lineScroll{}
				b.depth = 3
			}
		}
	}
	return surfaceResult{}, nil
}

func (b *mcpSurface) activateAction() tea.Cmd {
	s := b.current()
	if s == nil {
		return nil
	}
	actions := b.actions(s)
	if b.actionCursor < 0 || b.actionCursor >= len(actions) {
		return nil
	}
	// Reflect the action at once; the command's mcpRefreshMsg then brings the real result.
	switch actions[b.actionCursor] {
	case "View tools":
		b.tools.resetTop()
		b.depth = 2
		return nil
	case "Reconnect":
		s.Connecting, s.Connected, s.Disabled, s.Err, s.Tools = true, false, false, "", nil
		b.actionCursor = 0
		return mcpReconnectCmd(b.ctx, b.svc, s.Name)
	case "Enable":
		s.Connecting, s.Connected, s.Disabled, s.Err, s.Tools = true, false, false, "", nil
		b.actionCursor = 0
		return mcpSetEnabledCmd(b.ctx, b.svc, s.Name, true)
	case "Disable":
		s.Connecting, s.Connected, s.Disabled, s.Err, s.Tools = false, false, true, "", nil
		b.actionCursor = 0
		return mcpSetEnabledCmd(b.ctx, b.svc, s.Name, false)
	}
	return nil
}

func (b *mcpSurface) current() *MCPServerInfo {
	if b.serverCursor < 0 || b.serverCursor >= len(b.servers) {
		return nil
	}
	return &b.servers[b.serverCursor]
}

func (b *mcpSurface) currentTools() []MCPToolInfo {
	if s := b.current(); s != nil {
		return s.Tools
	}
	return nil
}

func (b *mcpSurface) actions(s *MCPServerInfo) []string {
	var a []string
	if s.Connected && len(s.Tools) > 0 {
		a = append(a, "View tools")
	}
	a = append(a, "Reconnect")
	if s.Disabled {
		a = append(a, "Enable")
	} else {
		a = append(a, "Disable")
	}
	return a
}

func (b *mcpSurface) hint() string {
	switch b.depth {
	case 0:
		return "↑/↓ to navigate · Enter to open · Esc to close"
	case 1:
		return "↑/↓ to navigate · Enter to select · Esc to back"
	case 2:
		return "↑/↓ to navigate · Enter for details · Esc to back"
	default:
		if b.detail.limit > 0 {
			return "↑/↓ to scroll · Esc to back"
		}
		return "Esc to back"
	}
}

// view keeps the budget's last row for the blank above the hint, which clampLines counts.
func (b *mcpSurface) view(width, maxHeight int) string {
	return panelRule(width) + "\n\n" + clampLines(b.body(lineWidth(width), maxHeight-1), maxHeight) + "\n" + dimStyle.Render("  "+b.hint())
}

// body renders the browser at line width w within rows screen lines.
func (b *mcpSurface) body(w, rows int) string {
	if len(b.servers) == 0 {
		return boldStyle.Render("MCP servers") + "\n\n" +
			dimStyle.Render("  No MCP servers configured. Press esc to close.") + "\n"
	}
	switch b.depth {
	case 0:
		return b.serverListView(w, rows)
	case 1:
		return b.serverDetailView(w)
	case 2:
		return b.toolListView(w, rows)
	default:
		return b.detail.window(b.toolDetailView(w), rows)
	}
}

func (b *mcpSurface) serverListView(w, rows int) string {
	var out strings.Builder
	head := boldStyle.Render("MCP servers") + "\n\n"
	out.WriteString(head)
	start, end := visibleWindow(len(b.servers), b.serverCursor, rows-strings.Count(head, "\n")-2)
	if start > 0 {
		out.WriteString(moreAboveLine(start))
	}
	for i := start; i < end; i++ {
		s := b.servers[i]
		marker := "  "
		if i == b.serverCursor {
			marker = "> "
		}
		name := marker + s.Name
		if i == b.serverCursor {
			name = boldStyle.Render(name)
		}
		// Floor at 8: a negative maxErr would select the verbose detail variant.
		status := mcpStatusText(s, max(w-lipgloss.Width(marker+s.Name)-1, 8))
		out.WriteString(name)
		out.WriteByte(' ')
		out.WriteString(status)
		out.WriteByte('\n')
	}
	if end < len(b.servers) {
		out.WriteString(moreBelowLine(len(b.servers) - end))
	}
	return out.String()
}

func (b *mcpSurface) serverDetailView(w int) string {
	s := b.current()
	if s == nil {
		return ""
	}
	var out strings.Builder
	out.WriteString("  " + boldStyle.Render(s.Name+" MCP Server") + "\n\n")
	out.WriteString(mcpField("Status", mcpStatusText(*s, -1)))
	if s.Transport != "" {
		out.WriteString(mcpField("Transport", dimStyle.Render(s.Transport)))
	}
	if s.Command != "" {
		out.WriteString(mcpField("Command", dimStyle.Render(s.Command)))
		if len(s.Args) > 0 {
			out.WriteString(mcpField("Args", dimStyle.Render(strings.Join(s.Args, " "))))
		}
	}
	if s.URL != "" {
		out.WriteString(mcpField("URL", dimStyle.Render(s.URL)))
	}
	loc := s.ConfigPath
	if loc == "" {
		loc = "(unknown)"
	}
	out.WriteString(mcpField("Config location", dimStyle.Render(loc)))
	if s.Connected {
		out.WriteString("  " + boldStyle.Render("Tools: ") + dimStyle.Render(fmt.Sprintf("%d tools", len(s.Tools))) + "\n")
		if n := len(s.Prompts); n > 0 {
			out.WriteString("  " + boldStyle.Render("Prompts: ") + dimStyle.Render(fmt.Sprintf("%d prompts — run /mcp__%s__<name>", n, s.Name)) + "\n")
		}
	}

	// Show the full error for a failed (not merely disabled) server.
	if !s.Connected && !s.Disabled && s.Err != "" {
		out.WriteString("\n  " + boldStyle.Render("Error:") + "\n")
		out.WriteString(errorStyle.Render(mcpWrap(s.Err, w, 2)) + "\n")
	}

	out.WriteString("\n")
	for i, act := range b.actions(s) {
		cursor := "  "
		if i == b.actionCursor {
			cursor = "> "
		}
		if i == b.actionCursor {
			out.WriteString(boldStyle.Render(cursor+act) + "\n")
		} else {
			out.WriteString(cursor + act + "\n")
		}
	}
	return out.String()
}

// mcpField renders "  Label:           value" with a bold label and the value as passed.
func mcpField(label, value string) string {
	return "  " + boldStyle.Render(fmt.Sprintf("%-17s", label+":")) + value + "\n"
}

func (b *mcpSurface) toolListView(w, rows int) string {
	s := b.current()
	if s == nil {
		return ""
	}
	var out strings.Builder
	head := boldStyle.Render("MCP · "+s.Name) + "\n\n"
	out.WriteString(head)
	if len(s.Tools) == 0 {
		out.WriteString(dimStyle.Render("  No tools. Press esc to go back."))
		out.WriteString("\n")
		return out.String()
	}
	budget := max(rows-strings.Count(head, "\n")-2, 1)
	descs := make([][]string, len(s.Tools))
	for i, t := range s.Tools {
		if t.Description != "" {
			descs[i] = strings.Split(wrapText(t.Description, w-4), "\n")
		}
	}
	// A description longer than the window is cut, or its row alone would overflow it.
	b.tools.rowHeight = func(i int) int { return min(1+len(descs[i]), budget) }
	b.tools.setRows(len(s.Tools), func(int) string { return "" })
	b.tools.followCursor(budget)
	b.tools.writeRows(&out, budget, w, func(i int, selected bool) string {
		name := "  " + s.Tools[i].Name
		if selected {
			name = boldStyle.Render("> " + s.Tools[i].Name)
		}
		if desc := descs[i][:b.tools.rowHeight(i)-1]; len(desc) > 0 {
			name += "\n" + dimStyle.Render(indentLines(strings.Join(desc, "\n"), "    "))
		}
		return name
	}, nil)
	return out.String()
}

func (b *mcpSurface) toolDetailView(w int) string {
	s := b.current()
	if s == nil || b.tools.cursor >= len(s.Tools) {
		return ""
	}
	t := s.Tools[b.tools.cursor]

	var out strings.Builder
	out.WriteString("  " + boldStyle.Render(t.Name) + "\n")
	out.WriteString("  " + dimStyle.Render(s.Name) + "\n\n")
	out.WriteString("  " + boldStyle.Render("Tool name: ") + dimStyle.Render(t.Name) + "\n")
	out.WriteString("  " + boldStyle.Render("Full name: ") + dimStyle.Render(t.FullName) + "\n\n")

	out.WriteString("  " + boldStyle.Render("Description:") + "\n")
	if t.Description != "" {
		out.WriteString(dimStyle.Render(mcpWrap(t.Description, w, 2)) + "\n")
	} else {
		out.WriteString("  " + dimStyle.Render("(none)") + "\n")
	}

	out.WriteString("\n  " + boldStyle.Render("Parameters:") + "\n")
	out.WriteString(mcpParamsView(t.Parameters, w))
	return out.String()
}

// mcpParamsView lists JSON-Schema parameters as "● name: type", truncating descriptions to width.
func mcpParamsView(schema map[string]any, w int) string {
	props, _ := schema["properties"].(map[string]any)
	if len(props) == 0 {
		return "    " + dimStyle.Render("(none)") + "\n"
	}
	required := map[string]bool{}
	if req, ok := schema["required"].([]any); ok {
		for _, r := range req {
			if name, ok := r.(string); ok {
				required[name] = true
			}
		}
	}
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)

	var out strings.Builder
	for _, n := range names {
		p, _ := props[n].(map[string]any)
		typ, _ := p["type"].(string)
		pdesc, _ := p["description"].(string)
		line := "    " + toolDotStyle.Render("●") + " " + boldStyle.Render(n)
		if typ != "" {
			line += ": " + dimStyle.Render(typ)
		}
		if required[n] {
			line += boldStyle.Render(" (required)")
		}
		descW := w - lipgloss.Width("    ● "+n+": "+typ+" (required)") - 3
		if pdesc != "" && descW > 8 {
			line += dimStyle.Render(" — " + truncateLine(pdesc, descW))
		}
		out.WriteString(line + "\n")
	}
	return out.String()
}

// mcpStatusText's negative maxErr selects the verbose detail-view variants.
func mcpStatusText(s MCPServerInfo, maxErr int) string {
	switch {
	case s.Connecting:
		return dimStyle.Render("… connecting")
	case s.Disabled:
		return dimStyle.Render("⊘ disabled")
	case s.Connected:
		if maxErr < 0 {
			return successStyle.Render("✔ connected")
		}
		return dimStyle.Render(fmt.Sprintf("✔ %d tools", len(s.Tools)))
	case s.Err != "":
		if maxErr < 0 {
			return warnStyle.Render("✗ failed")
		}
		if maxErr < 8 {
			maxErr = 8
		}
		return errorStyle.Render("✗ " + truncateLine(mcpShortError(s.Err), maxErr))
	default:
		return dimStyle.Render("… connecting")
	}
}

// mcpShortError keeps a wrapped Go error's root cause, its last ": " segment.
func mcpShortError(msg string) string {
	if _, after, ok := strings.CutLast(msg, ": "); ok {
		return after
	}
	return msg
}

func mcpWrap(text string, w, indent int) string {
	w -= indent
	if w < 20 {
		w = 20
	}
	return indentLines(wrapText(text, w), strings.Repeat(" ", indent))
}
