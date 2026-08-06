package tui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

var hiddenTranscriptTools = map[string]bool{"AskUserQuestion": true}

func hiddenTranscriptTool(name string) bool { return hiddenTranscriptTools[name] }

func askQuestionFromArgs(argsJSON string) string {
	var a struct {
		Question string `json:"question"`
	}
	_ = json.Unmarshal([]byte(argsJSON), &a)
	return a.Question
}

// taskCallFromArgs recovers a Task call's display label the way the tool
// itself does — the description, else the clipped prompt — plus its custom
// agent type.
func taskCallFromArgs(argsJSON string) (description, agentType string) {
	var a struct {
		Description  string `json:"description"`
		Prompt       string `json:"prompt"`
		SubagentType string `json:"subagent_type"`
	}
	_ = json.Unmarshal([]byte(argsJSON), &a)
	if a.Description == "" {
		a.Description = clip(a.Prompt, 40)
	}
	return a.Description, a.SubagentType
}

// subagentNoticeHeads open the user-role message the harness writes when a
// child reports back.
var subagentNoticeHeads = map[string]bool{"Background subagent": true, "Message from subagent": true}

// subagentNotice is a parsed delivery header. silent marks the interrupted
// form, which the live path writes for the model alone — the child's own block
// already reads interrupted — so a replay must not draw a line for it either.
type subagentNotice struct {
	id, description, preview string
	interim, silent          bool
}

// parseSubagentNotice reads a "[Background subagent <id> (<desc>) completed]"
// header; nil for any other notice, which keeps its full text.
func parseSubagentNotice(text string) *subagentNotice {
	head, body, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if !strings.HasPrefix(head, "[") || !strings.HasSuffix(head, "]") {
		return nil
	}
	head = head[1 : len(head)-1]
	kind, rest, found := strings.Cut(head, " subagent ")
	if !found || !subagentNoticeHeads[kind+" subagent"] {
		return nil
	}
	id, rest, found := strings.Cut(rest, " (")
	if !found {
		return nil
	}
	// A spawner-chosen description may hold its own parentheses, so the header's
	// closer is the last one, not the first.
	end := strings.LastIndex(rest, ")")
	if end < 0 {
		return nil
	}
	n := &subagentNotice{
		id:          id,
		description: rest[:end],
		interim:     kind == "Message from",
		silent:      strings.Contains(rest[end+1:], "was interrupted"),
	}
	// The closing "(pass <id> as task_id …)" line is addressed to the model, and
	// is the whole body when an interrupted child returned no report.
	lines := strings.Split(body, "\n")
	if k := len(lines); k > 0 && strings.HasPrefix(strings.TrimSpace(lines[k-1]), "(pass ") {
		body = strings.Join(lines[:k-1], "\n")
	}
	n.preview = firstNonEmptyLine(body, 70)
	return n
}

// firstNonEmptyLine clips a report to its first non-blank line.
func firstNonEmptyLine(text string, max int) string {
	for line := range strings.SplitSeq(text, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return clip(s, max)
		}
	}
	return ""
}

// summarizeToolArgs renders a compact argument summary, omitting large/noisy fields like file contents.
func summarizeToolArgs(argsJSON string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &m); err != nil || len(m) == 0 {
		return ""
	}

	seen := make(map[string]bool, len(m))
	var parts []string
	add := func(k string) {
		v, ok := m[k]
		if !ok || seen[k] {
			return
		}
		seen[k] = true
		parts = append(parts, formatArgKV(k, v))
	}

	// Salient keys first, in a stable order, then the rest alphabetically.
	for _, k := range []string{"command", "pattern", "path", "file_path", "glob", "url", "query", "output_mode", "question", "header"} {
		add(k)
	}
	var rest []string
	for k := range m {
		switch k {
		case "content", "new_string", "old_string", "edits", "options":
			continue // too large to inline
		}
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		add(k)
	}

	// ansi.Truncate counts display width (escape codes are zero-width) and never
	// splits a sequence, so the OSC 8 hyperlink emitted for url args survives.
	return ansi.Truncate(strings.Join(parts, ", "), 100, "...")
}

func formatArgKV(k string, v any) string {
	vs, ok := v.(string)
	if !ok {
		return fmt.Sprintf("%s: %v", k, v)
	}
	display := fmt.Sprintf("%q", clip(strings.ReplaceAll(vs, "\n", " "), 50))
	if k == "url" && (strings.HasPrefix(vs, "http://") || strings.HasPrefix(vs, "https://")) {
		// Target the full URL with an OSC 8 hyperlink so cmd+click follows it.
		// Otherwise the terminal linkifies the visible text, which ends in a
		// truncation ellipsis and resolves to a broken link.
		display = hyperlink(vs, display)
	}
	return fmt.Sprintf("%s: %s", k, display)
}

// hyperlink wraps text in an OSC 8 link so terminals make it clickable.
func hyperlink(uri, text string) string {
	return ansi.SetHyperlink(uri) + text + ansi.ResetHyperlink()
}

// sanitizeLabel makes model-controlled text safe for UI chrome: newlines and
// tabs flatten to spaces, and remaining control/escape characters are stripped
// so the text cannot move the cursor or spoof other rows.
func sanitizeLabel(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case r < 0x20 || r == 0x7f:
			return -1
		}
		return r
	}, s)
}

// sanitizePanelText makes model-controlled multi-line text safe for footer
// panels: newlines survive for wrapping, tabs flatten to spaces, and every
// other control/escape character is stripped so a hostile command cannot move
// the cursor, overwrite rendered rows, or hide its own tail from the user.
func sanitizePanelText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case r == '\n':
			return r
		case r < 0x20 || r == 0x7f:
			return -1
		}
		return r
	}, s)
}

// Clip truncates to max runes with an ellipsis, for label-length strings
// anywhere in the CLI.
func Clip(s string, max int) string { return clip(s, max) }

// SummarizeToolArgs renders a compact one-line tool-argument summary, for the
// non-interactive (-p) output to match the transcript's tool header.
func SummarizeToolArgs(argsJSON string) string { return summarizeToolArgs(argsJSON) }

// SummarizeToolResult condenses a tool result to one line, for the
// non-interactive (-p) output to match the collapsed transcript block.
func SummarizeToolResult(result string) string { return summarizeToolResult(result) }

// clip shortens s to at most max runes, appending an ellipsis when truncated. It
// is rune-aware so it never splits a multi-byte UTF-8 character mid-sequence.
func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 3 {
		return string(r[:max])
	}
	return string(r[:max-3]) + "..."
}

// summarizeToolResult condenses a tool result to a single concise line, noting
// how many additional lines were elided.
func summarizeToolResult(result string) string {
	result = strings.TrimRight(result, "\n")
	if strings.TrimSpace(result) == "" {
		return "(no output)"
	}
	lines := strings.Split(result, "\n")
	first := clip(strings.TrimSpace(lines[0]), 100)
	if len(lines) > 1 {
		return fmt.Sprintf("%s  (+%d lines)", first, len(lines)-1)
	}
	return first
}

// AgentColorNames lists every renderable agent color, ordered for
// auto-assignment (red last so it keeps its error connotation longest).
// agentColorStyle must resolve each entry.
var AgentColorNames = []string{"blue", "green", "yellow", "purple", "cyan", "orange", "pink", "red"}

var agentColorCodes = map[string]string{
	"red": "9", "blue": "12", "green": "10", "yellow": "11",
	"purple": "13", "orange": "208", "pink": "213", "cyan": "14",
}

// agentColorStyle maps an agent definition's color name to a foreground style;
// unknown or empty names report false and use the default styling.
func agentColorStyle(name string) (lipgloss.Style, bool) {
	code, ok := agentColorCodes[name]
	if !ok {
		return lipgloss.Style{}, false
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(code)), true
}
