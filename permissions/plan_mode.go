package permissions

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

// planAllowedTools are auto-approved in plan mode: reads plus planning tools.
var planAllowedTools = map[string]bool{
	"ReadFile":        true,
	"GlobSearch":      true,
	"GrepSearch":      true,
	"WebFetch":        true,
	"WebSearch":       true,
	"AskUserQuestion": true,
	"TodoWrite":       true,
	"Skill":           true,
	"ToolSearch":      true,
	"ExitPlanMode":    true,
}

// decidePlan gates tool calls while in plan mode. Reads and planning tools are
// allowed, file edits are allowed only against plan files, and shell is denied.
func decidePlan(tool string, args json.RawMessage) Decision {
	if strings.HasPrefix(tool, "lsp_") || planAllowedTools[tool] {
		return Decision{Allow: true}
	}
	if tool == "Bash" {
		return Decision{Allow: false, Reason: "plan mode forbids shell execution"}
	}
	if tool == "EditFile" || tool == "WriteFile" {
		if isPlanFile(extractPath(args)) {
			return Decision{Allow: true}
		}
		return Decision{Allow: false, Reason: "plan mode only allows edits to plan files (PLAN.md, plan.md, **/plans/**/*.md)"}
	}
	return Decision{Allow: false, Reason: tool + " is not available in plan mode"}
}

// isPlanFile reports whether path is a plan document editable in plan mode.
func isPlanFile(p string) bool {
	if p == "" {
		return false
	}
	base := filepath.Base(p)
	if strings.EqualFold(base, "PLAN.md") || strings.EqualFold(base, "plan.md") {
		return true
	}
	if strings.HasSuffix(strings.ToLower(base), ".md") {
		slashed := filepath.ToSlash(p)
		if strings.HasPrefix(slashed, "plans/") || strings.Contains(slashed, "/plans/") {
			return true
		}
	}
	return false
}

// extractPath pulls the "path", "file_path", or "url" argument from raw tool
// args — the comparable value an allowlist entry matches against. WebFetch sends
// its target as "url", so reading only path/file_path would make a configured
// WebFetch(...) allowlist entry never match a real call.
func extractPath(args json.RawMessage) string {
	var m struct {
		Path     string `json:"path"`
		FilePath string `json:"file_path"`
		URL      string `json:"url"`
	}
	_ = json.Unmarshal(args, &m)
	switch {
	case m.Path != "":
		return m.Path
	case m.FilePath != "":
		return m.FilePath
	default:
		return m.URL
	}
}
