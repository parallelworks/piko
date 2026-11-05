package serverapi

import (
	"strings"
	"unicode"
)

// SplitSlashInvocation parses "/name args"; every dispatch path shares it so a prompt can't resolve differently.
func SplitSlashInvocation(text string) (name, args string, ok bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") || len(text) == 1 {
		return "", "", false
	}
	rest := text[1:]
	// TrimSpace from the separator on: a fixed +1 slice would leave orphan bytes
	// after a multi-byte whitespace rune.
	if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
		return rest[:i], strings.TrimSpace(rest[i:]), true
	}
	return rest, "", true
}

// Label is the usage with any aliases after the name: "/remote-control (rc) [on|off|status]".
func (c SlashCommand) Label() string {
	usage := c.Usage
	if usage == "" {
		usage = "/" + c.Name
	}
	if len(c.Aliases) == 0 {
		return usage
	}
	name, args, _ := strings.Cut(usage, " ")
	return strings.TrimSpace(name + " (" + strings.Join(c.Aliases, ", ") + ") " + args)
}

// AgentColorNames is ordered for auto-assignment, red last so it keeps its error connotation longest; clients must render every name.
var AgentColorNames = []string{"blue", "green", "yellow", "purple", "cyan", "orange", "pink", "red"}

// ClaudeModelPrefix marks a model that runs through Claude Code instead of a platform provider.
const ClaudeModelPrefix = "claude-code/"

func IsClaudeModel(model string) bool { return strings.HasPrefix(model, ClaudeModelPrefix) }
