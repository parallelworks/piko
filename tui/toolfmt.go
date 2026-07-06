package tui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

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
