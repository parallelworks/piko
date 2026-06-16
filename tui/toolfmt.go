package tui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// summarizeToolArgs renders a tool call's JSON arguments as a compact
// argument summary, e.g. `pattern: "admin", output_mode: "count"`.
// Large/noisy fields (file contents, edit bodies) are omitted.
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
	for _, k := range []string{"command", "pattern", "path", "file_path", "glob", "url", "query", "output_mode"} {
		add(k)
	}
	var rest []string
	for k := range m {
		switch k {
		case "content", "new_string", "old_string", "edits":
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

	return clip(strings.Join(parts, ", "), 100)
}

func formatArgKV(k string, v any) string {
	if vs, ok := v.(string); ok {
		vs = clip(strings.ReplaceAll(vs, "\n", " "), 50)
		return fmt.Sprintf("%s: %q", k, vs)
	}
	return fmt.Sprintf("%s: %v", k, v)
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
