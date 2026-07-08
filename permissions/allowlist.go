package permissions

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
)

type allowEntry struct {
	raw     string // the rule as written, e.g. "Bash(git status:*)"
	tool    string // "Bash", "ReadFile", ...
	pattern string // inner glob, e.g. "git status:*"; empty for whole-tool entries
	whole   bool   // true for plain "ReadFile" entries (whitelist every call)
}

// Allowlist pre-approves specific tool invocations from --allowedTools or
// settings, so they never prompt.
type Allowlist struct {
	entries []allowEntry
}

// NewAllowlist parses raw entries, skipping any that fail to parse.
func NewAllowlist(raw []string) *Allowlist {
	a := &Allowlist{}
	for _, s := range raw {
		if e, err := ParseEntry(s); err == nil {
			a.entries = append(a.entries, e)
		}
	}
	return a
}

func ParseEntry(s string) (allowEntry, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return allowEntry{}, errors.New("empty allowlist entry")
	}
	open := strings.IndexByte(s, '(')
	if open < 0 {
		return allowEntry{raw: s, tool: s, whole: true}, nil
	}
	if !strings.HasSuffix(s, ")") {
		return allowEntry{}, fmt.Errorf("malformed allowlist entry %q: missing closing paren", s)
	}
	tool := strings.TrimSpace(s[:open])
	if tool == "" {
		return allowEntry{}, fmt.Errorf("malformed allowlist entry %q: empty tool name", s)
	}
	return allowEntry{raw: s, tool: tool, pattern: s[open+1 : len(s)-1]}, nil
}

// Entries returns the raw rule strings, in order.
func (a *Allowlist) Entries() []string {
	out := make([]string, len(a.entries))
	for i, e := range a.entries {
		out[i] = e.raw
	}
	return out
}

// Matches reports whether any entry pre-approves this tool invocation. For Bash every sub-command must be individually allowlisted to prevent smuggling via compound commands.
func (a *Allowlist) Matches(tool string, args json.RawMessage) bool {
	if tool == "Bash" {
		return a.matchesBash(commandString(tool, args))
	}
	value := commandString(tool, args)
	for _, e := range a.entries {
		if e.tool != tool {
			continue
		}
		if e.whole {
			return true
		}
		if matchPattern(e.pattern, value) {
			return true
		}
	}
	return false
}

// MatchesResolvedPath reports whether a path-scoped entry pre-approves the
// canonical resolved path for this tool. Whole-tool entries deliberately do
// not match: they suppress prompts for in-policy calls but must not widen a
// tool's filesystem scope (e.g. a bare ReadFile entry saved before
// outside-workspace reads existed must not become a filesystem-wide grant).
func (a *Allowlist) MatchesResolvedPath(tool, path string) bool {
	for _, e := range a.entries {
		if e.tool != tool || e.whole {
			continue
		}
		if matchPattern(e.pattern, path) {
			return true
		}
	}
	return false
}

// matchesBash requires every sub-command to be individually allowlisted; command substitution is never auto-approved.
func (a *Allowlist) matchesBash(command string) bool {
	if strings.Contains(command, "$(") || strings.Contains(command, "`") {
		return false
	}
	segments := splitBashSegments(command)
	if len(segments) == 0 {
		return false
	}
	for _, seg := range segments {
		if !a.matchesBashSegment(seg) {
			return false
		}
	}
	return true
}

func (a *Allowlist) matchesBashSegment(seg string) bool {
	for _, e := range a.entries {
		if e.tool != "Bash" {
			continue
		}
		if e.whole {
			return true
		}
		if matchPattern(e.pattern, seg) {
			return true
		}
	}
	return false
}

// splitBashSegments splits on &&, ||, |, ;, &, and newlines; splitting on & prevents `git status & curl evil` from matching `Bash(git status:*)`.
func splitBashSegments(cmd string) []string {
	cmd = strings.ReplaceAll(cmd, "&&", "\n")
	cmd = strings.ReplaceAll(cmd, "||", "\n")
	cmd = strings.ReplaceAll(cmd, "&", "\n")
	cmd = strings.ReplaceAll(cmd, ";", "\n")
	cmd = strings.ReplaceAll(cmd, "|", "\n")
	var segs []string
	for s := range strings.SplitSeq(cmd, "\n") {
		if s = strings.TrimSpace(s); s != "" {
			segs = append(segs, s)
		}
	}
	return segs
}

func commandString(tool string, args json.RawMessage) string {
	if tool == "Bash" {
		var m struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(args, &m)
		return m.Command
	}
	return extractPath(args)
}

// ":*" suffix matches any arguments for a prefix; "/**" matches a directory
// and everything under it; otherwise path.Match with exact-equality fallback.
func matchPattern(pattern, value string) bool {
	value = strings.TrimSpace(value)
	if prefix, ok := strings.CutSuffix(pattern, ":*"); ok {
		return value == prefix || strings.HasPrefix(value, prefix+" ")
	}
	if prefix, ok := strings.CutSuffix(pattern, "/**"); ok {
		return value == prefix || strings.HasPrefix(value, prefix+"/")
	}
	if ok, err := path.Match(pattern, value); err == nil && ok {
		return true
	}
	return pattern == value
}
