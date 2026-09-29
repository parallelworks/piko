package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// HooksStatus is the configured-hooks snapshot for the /hooks browser.
type HooksStatus struct {
	Available    bool // a hook engine is attached to the session
	Disabled     bool // disableAllHooks is set; nothing fires
	HasUntrusted bool // project hooks exist that /hooks trust would enable
	Events       []HookEventInfo
	Activity     []string // recent-dispatch log lines
}

// HookEventInfo is one lifecycle event and its configured hooks.
type HookEventInfo struct {
	Name         string
	Description  string
	MatcherField string // payload field matchers test; "" = matcher-less event
	Dormant      bool
	DormantNote  string
	Matchers     []HookMatcherInfo
}

// HookMatcherInfo is one matcher group under an event.
type HookMatcherInfo struct {
	Matcher string // "*" for match-all
	Hooks   []HookInfo
}

// HookInfo is one configured hook handler.
type HookInfo struct {
	Display   string  // the command / URL / prompt summary
	Type      string  // command, http, mcp_tool, prompt, agent
	Timeout   float64 // seconds; 0 = event default
	Source    string  // settings file it came from
	Untrusted bool    // project hook awaiting /hooks trust
}

func (e HookEventInfo) hookCount() (total, untrusted int) {
	for _, m := range e.Matchers {
		for _, h := range m.Hooks {
			total++
			if h.Untrusted {
				untrusted++
			}
		}
	}
	return total, untrusted
}

// flatHooks flattens a matcher-less event's groups into one hook list.
func (e HookEventInfo) flatHooks() []HookInfo {
	var out []HookInfo
	for _, m := range e.Matchers {
		out = append(out, m.Hooks...)
	}
	return out
}

// hooksSurface is /hooks: events → matchers → hooks → detail; matcher-less events skip matchers.
type hooksSurface struct {
	status        HooksStatus
	events        picker // windowed cursor over status.Events
	matcherCursor int
	hookCursor    int
	depth         int
	rows          int // body height from the last render, which keys page the event list against
}

func newHooksSurface(svc HooksService) *hooksSurface {
	b := &hooksSurface{status: svc.HookStatus()}
	b.events.setRows(len(b.status.Events), func(int) string { return "" })
	return b
}

func (*hooksSurface) id() string { return "hooks" }

func (*hooksSurface) bindings() []key.Binding { return browserKeys.all() }

func (b *hooksSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	if msg, ok := msg.(tea.KeyPressMsg); ok {
		return b.handleKey(msg), nil
	}
	return surfaceResult{}, nil
}

func (b *hooksSurface) currentEvent() *HookEventInfo {
	if b.events.cursor < 0 || b.events.cursor >= len(b.status.Events) {
		return nil
	}
	return &b.status.Events[b.events.cursor]
}

// skipsMatchers reports whether the selected event has no matcher level.
func (b *hooksSurface) skipsMatchers() bool {
	e := b.currentEvent()
	return e == nil || e.MatcherField == ""
}

// currentHooks is the hook list the cursor moves over at the current depth.
func (b *hooksSurface) currentHooks() []HookInfo {
	e := b.currentEvent()
	if e == nil {
		return nil
	}
	if b.skipsMatchers() {
		return e.flatHooks()
	}
	if b.matcherCursor < 0 || b.matcherCursor >= len(e.Matchers) {
		return nil
	}
	return e.Matchers[b.matcherCursor].Hooks
}

// hookListDepth is the depth where the hook list lives for the selected event.
func (b *hooksSurface) hookListDepth() int {
	if b.skipsMatchers() {
		return 1
	}
	return 2
}

func (b *hooksSurface) handleKey(msg tea.KeyPressMsg) surfaceResult {
	listRows := b.listRows(b.rows, len(b.activityLines()))
	switch {
	case key.Matches(msg, browserKeys.page):
		// Past the event list the details don't scroll, so paging reaches the transcript.
		if b.depth > 0 {
			return surfaceResult{page: msg.String()}
		}
		b.events.page(msg.String(), listRows)
	case key.Matches(msg, browserKeys.back):
		if b.depth > 0 {
			b.depth--
			return surfaceResult{}
		}
		return surfaceResult{close: true}
	case key.Matches(msg, browserKeys.close):
		return surfaceResult{close: true}
	case key.Matches(msg, browserKeys.up):
		switch b.depth {
		case 0:
			b.events.moveUp()
			b.events.followCursor(listRows)
		case b.hookListDepth():
			if b.hookCursor > 0 {
				b.hookCursor--
			}
		case 1:
			if b.matcherCursor > 0 {
				b.matcherCursor--
			}
		}
	case key.Matches(msg, browserKeys.down):
		switch b.depth {
		case 0:
			b.events.moveDown()
			b.events.followCursor(listRows)
		case b.hookListDepth():
			if b.hookCursor < len(b.currentHooks())-1 {
				b.hookCursor++
			}
		case 1:
			if e := b.currentEvent(); e != nil && b.matcherCursor < len(e.Matchers)-1 {
				b.matcherCursor++
			}
		}
	case key.Matches(msg, browserKeys.open):
		switch b.depth {
		case 0:
			b.matcherCursor, b.hookCursor = 0, 0
			b.depth = 1
		case b.hookListDepth():
			if len(b.currentHooks()) > 0 {
				b.depth++
			}
		case 1:
			// Matcher list; an empty event's depth-1 info view has nothing to enter.
			if e := b.currentEvent(); e != nil && len(e.Matchers) > 0 {
				b.hookCursor = 0
				b.depth = 2
			}
		}
	}
	return surfaceResult{}
}

func (b *hooksSurface) hint() string {
	detailDepth := b.hookListDepth() + 1
	switch {
	case b.depth == 0:
		return "↑/↓ to navigate · Enter to open · PgUp/PgDn to page · Esc to close"
	case b.depth >= detailDepth:
		return "Esc to back"
	default:
		e := b.currentEvent()
		if e != nil && len(e.Matchers) == 0 {
			return "Esc to back"
		}
		return "↑/↓ to navigate · Enter for details · Esc to back"
	}
}

// view leads with the menus' accent rule; the clamp only guards the taller detail views.
func (b *hooksSurface) view(width, maxHeight int) string {
	b.rows = maxHeight
	return panelRule(width) + "\n\n" + clampLines(b.body(lineWidth(width), maxHeight), maxHeight) + "\n" + dimStyle.Render("  "+b.hint())
}

// body renders the browser at line width w within maxLines screen lines.
func (b *hooksSurface) body(w, maxLines int) string {
	if !b.status.Available {
		return boldStyle.Render("Hooks") + "\n\n" +
			dimStyle.Render("  Hooks are not initialized for this session. Press esc to close.") + "\n"
	}
	switch b.depth {
	case 0:
		return b.eventListView(w, maxLines)
	case 1:
		if e := b.currentEvent(); e != nil && len(e.Matchers) == 0 {
			return b.emptyEventView(w)
		}
		if b.skipsMatchers() {
			return b.hookListView(w, maxLines)
		}
		return b.matcherListView(w, maxLines)
	default:
		if b.depth == b.hookListDepth() {
			return b.hookListView(w, maxLines)
		}
		return b.hookDetailView(w)
	}
}

// eventListView is the top-level menu: every event with its description and hook count.
func (b *hooksSurface) eventListView(w, maxLines int) string {
	var out strings.Builder
	out.WriteString(boldStyle.Render("Hooks"))
	out.WriteString("\n")
	out.WriteString(oneLine(dimStyle.Render("Hooks run your commands on lifecycle events. Configured in settings files; edits apply after /hooks reload."), w) + "\n")
	if b.status.Disabled {
		out.WriteString(oneLine(warnStyle.Render("⚠ All hooks are DISABLED (disableAllHooks is set in your user settings)."), w) + "\n")
	}
	if b.status.HasUntrusted {
		out.WriteString(oneLine(warnStyle.Render("⚠ Untrusted project hooks are NOT running — review them below, then run /hooks trust."), w) + "\n")
	}
	out.WriteString("\n")

	activity := b.activityLines()
	listRows := b.listRows(maxLines, len(activity))
	b.events.writeRows(&out, listRows, w, func(i int, selected bool) string {
		return b.eventRow(i, selected)
	}, nil)
	for _, ln := range activity {
		out.WriteString(oneLine(ln, w) + "\n")
	}
	return out.String()
}

// listRows is the event list's row budget (maxLines minus header, activity, and
// the two "more" markers), shared by renderer and key handler so scroll agrees.
func (b *hooksSurface) listRows(maxLines, activityLines int) int {
	header := 5 // title + explainer + blank + "↑ more" + "↓ more"
	if b.status.Disabled {
		header++
	}
	if b.status.HasUntrusted {
		header++
	}
	return max(maxLines-header-activityLines, 3)
}

const maxHookActivityLines = 3

// activityLines is the recent-dispatch footer under the event list.
func (b *hooksSurface) activityLines() []string {
	if len(b.status.Activity) == 0 {
		return nil
	}
	recent := b.status.Activity
	if len(recent) > maxHookActivityLines {
		recent = recent[len(recent)-maxHookActivityLines:]
	}
	lines := []string{"", boldStyle.Render("Recent activity:")}
	for _, a := range recent {
		lines = append(lines, dimStyle.Render("  "+a))
	}
	return lines
}

func (b *hooksSurface) eventRow(i int, selected bool) string {
	e := b.status.Events[i]
	marker := "  "
	if selected {
		marker = "> "
	}
	name := fmt.Sprintf("%s%2d. %s", marker, i+1, e.Name)
	if selected {
		name = boldStyle.Render(name)
	}
	line := name + dimStyle.Render(" - "+e.Description)
	total, untrusted := e.hookCount()
	if total > 0 {
		line += "  " + successStyle.Render(plural(total, "hook"))
		if untrusted > 0 {
			line += warnStyle.Render(fmt.Sprintf(" (%d untrusted)", untrusted))
		}
	}
	if e.Dormant {
		line += dimStyle.Render("  · dormant")
	}
	return line
}

// eventHeader is the "PreToolUse - Before tool execution" heading on detail levels.
func (b *hooksSurface) eventHeader() string {
	e := b.currentEvent()
	if e == nil {
		return ""
	}
	out := "  " + boldStyle.Render(e.Name) + dimStyle.Render(" - "+e.Description) + "\n"
	if e.Dormant {
		out += "  " + dimStyle.Render("Dormant: "+e.DormantNote) + "\n"
	}
	return out + "\n"
}

// emptyEventView explains how to configure a hook for an unconfigured event.
func (b *hooksSurface) emptyEventView(w int) string {
	e := b.currentEvent()
	if e == nil {
		return ""
	}
	var out strings.Builder
	out.WriteString(b.eventHeader())
	out.WriteString(dimStyle.Render("  No hooks configured for this event.") + "\n\n")
	msg := "Add one under the \"hooks\" key in ~/.config/pw/code.json or <workspace>/.agents/settings.json, then run /hooks reload."
	out.WriteString(dimStyle.Render(mcpWrap(msg, w, 2)) + "\n")
	return out.String()
}

// visibleWindow returns the [start,end) slice of n cursor-driven rows that fits
// in budget lines while keeping the cursor visible, mirroring picker.followCursor.
func visibleWindow(n, cursor, budget int) (start, end int) {
	if budget < 1 {
		budget = 1
	}
	if n <= budget {
		return 0, n
	}
	start = max(cursor-budget/2, 0)
	end = start + budget
	if end > n {
		end = n
		start = end - budget
	}
	return start, end
}

func (b *hooksSurface) matcherListView(w, maxLines int) string {
	e := b.currentEvent()
	if e == nil {
		return ""
	}
	var out strings.Builder
	header := b.eventHeader() + "  " + boldStyle.Render("Matchers") + dimStyle.Render(" (on "+e.MatcherField+"):") + "\n"
	out.WriteString(header)
	budget := max(maxLines-strings.Count(header, "\n")-2, 1)
	start, end := visibleWindow(len(e.Matchers), b.matcherCursor, budget)
	if start > 0 {
		out.WriteString(moreAboveLine(start))
	}
	for i := start; i < end; i++ {
		m := e.Matchers[i]
		marker := "  "
		if i == b.matcherCursor {
			marker = "> "
		}
		name := marker + m.Matcher
		if i == b.matcherCursor {
			name = boldStyle.Render(name)
		}
		line := "  " + name + "  " + dimStyle.Render(plural(len(m.Hooks), "hook"))
		if n := untrustedCount(m.Hooks); n > 0 {
			line += warnStyle.Render(fmt.Sprintf(" (%d untrusted)", n))
		}
		out.WriteString(oneLine(line, w) + "\n")
	}
	if end < len(e.Matchers) {
		out.WriteString(moreBelowLine(len(e.Matchers) - end))
	}
	return out.String()
}

func (b *hooksSurface) hookListView(w, maxLines int) string {
	e := b.currentEvent()
	if e == nil {
		return ""
	}
	var out strings.Builder
	header := b.eventHeader()
	if !b.skipsMatchers() && b.matcherCursor < len(e.Matchers) {
		header += "  " + boldStyle.Render("Matcher: ") + e.Matchers[b.matcherCursor].Matcher + "\n\n"
	}
	out.WriteString(header)
	list := b.currentHooks()
	budget := max(maxLines-strings.Count(header, "\n")-2, 1)
	start, end := visibleWindow(len(list), b.hookCursor, budget)
	if start > 0 {
		out.WriteString(moreAboveLine(start))
	}
	for i := start; i < end; i++ {
		h := list[i]
		marker := "  "
		if i == b.hookCursor {
			marker = "> "
		}
		line := marker + "[" + h.Type + "] " + h.Display
		if i == b.hookCursor {
			line = boldStyle.Render(line)
		}
		if h.Untrusted {
			line += warnStyle.Render("  ⊘ untrusted")
		}
		out.WriteString(oneLine("  "+line, w) + "\n")
	}
	if end < len(list) {
		out.WriteString(moreBelowLine(len(list) - end))
	}
	return out.String()
}

func (b *hooksSurface) hookDetailView(w int) string {
	e := b.currentEvent()
	hooks := b.currentHooks()
	if e == nil || b.hookCursor < 0 || b.hookCursor >= len(hooks) {
		return ""
	}
	h := hooks[b.hookCursor]
	var out strings.Builder
	out.WriteString(b.eventHeader())
	if !b.skipsMatchers() && b.matcherCursor < len(e.Matchers) {
		out.WriteString(mcpField("Matcher", e.Matchers[b.matcherCursor].Matcher))
	}
	out.WriteString(mcpField("Type", h.Type))
	timeout := "event default"
	if h.Timeout > 0 {
		timeout = fmt.Sprintf("%gs", h.Timeout)
	}
	out.WriteString(mcpField("Timeout", dimStyle.Render(timeout)))
	out.WriteString(mcpField("Config location", dimStyle.Render(h.Source)))
	if h.Untrusted {
		out.WriteString("  " + warnStyle.Render("⊘ Untrusted project hook — not running until /hooks trust") + "\n")
	}
	out.WriteString("\n  " + boldStyle.Render(hookBodyLabel(h.Type)+":") + "\n")
	out.WriteString(dimStyle.Render(mcpWrap(h.Display, w, 2)) + "\n")
	return out.String()
}

// hookBodyLabel names a hook's payload for the detail view.
func hookBodyLabel(kind string) string {
	switch kind {
	case "command":
		return "Command"
	case "http":
		return "URL"
	case "mcp_tool":
		return "Tool"
	case "prompt", "agent":
		return "Prompt"
	default:
		return "Definition"
	}
}

func untrustedCount(hooks []HookInfo) int {
	n := 0
	for _, h := range hooks {
		if h.Untrusted {
			n++
		}
	}
	return n
}
