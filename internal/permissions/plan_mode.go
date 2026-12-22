package permissions

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

// planAllowedTools are auto-approved in plan mode: reads plus planning tools.
// Task is here because a child follows this engine (Engine.Follow), so plan's
// gate reaches everything it does; delegated exploration is how a large plan
// gets researched. SendMessage stays out: the session it reaches is not gated.
// ArchiveSession changes nothing in the workspace, and opening the session undoes it.
var planAllowedTools = map[string]bool{
	"ArchiveSession":  true,
	"ReadFile":        true,
	"NotebookRead":    true,
	"ReadVideo":       true,
	"GlobSearch":      true,
	"GrepSearch":      true,
	"WebFetch":        true,
	"WebSearch":       true,
	"AskUserQuestion": true,
	"TodoWrite":       true,
	"get_goal":        true,
	"create_goal":     true,
	"update_goal":     true,
	"Skill":           true,
	"ToolSearch":      true,
	"ExitPlanMode":    true,
	"Task":            true,
	"TaskStop":        true,
	"BashOutput":      true,
	"KillShell":       true,
}

// decidePlan gates tool calls while in plan mode. Reads and planning tools are
// allowed, shell is allowed only where it inspects without mutating, and file
// edits are allowed only against plan files.
func decidePlan(tool string, args json.RawMessage) Decision {
	if strings.HasPrefix(tool, "lsp_") || planAllowedTools[tool] {
		return Decision{Allow: true}
	}
	if tool == "Bash" {
		return decideNonMutatingBash(extractCommand(args), ModePlan)
	}
	if tool == "EditFile" || tool == "WriteFile" {
		if IsPlanFile(extractPath(args)) {
			return Decision{Allow: true}
		}
		return Decision{Allow: false, Reason: "plan mode only allows edits to plan files (PLAN.md, plan.md, **/plans/**/*.md)"}
	}
	return Decision{Allow: false, Reason: tool + " is not available in plan mode"}
}

// IsPlanFile reports whether path is a plan document editable in plan mode.
func IsPlanFile(p string) bool {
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

// extractCommand pulls the shell command from raw Bash tool args.
func extractCommand(args json.RawMessage) string {
	var m struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(args, &m)
	return m.Command
}

// extractPath pulls the "path", "file_path", or "url" field from raw tool args; WebFetch uses "url" so all three are checked.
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
