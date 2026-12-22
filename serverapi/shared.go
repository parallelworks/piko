package serverapi

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

func IsOrgModel(model string) bool {
	return strings.HasPrefix(model, "org:")
}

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

// AntigravityModelPrefix marks a model that runs through Google's Antigravity CLI over the Agent Client Protocol.
const AntigravityModelPrefix = "acp/antigravity/"

func IsAntigravityModel(model string) bool { return strings.HasPrefix(model, AntigravityModelPrefix) }

// BesideModel is name as a model of the program current runs in when it's a bare one, such as sonnet or gemini-4-neon.
func BesideModel(current, name string) string {
	switch {
	case name == "" || strings.Contains(name, "/"):
		return name
	case IsClaudeModel(current):
		return ClaudeModelPrefix + name
	case IsAntigravityModel(current):
		return AntigravityModelPrefix + name
	}
	return name
}

// ClaudeUsageLimitsUnavailable stands in for the usage of an account Claude Code has reported no subscription limits for yet.
const ClaudeUsageLimitsUnavailable = "Subscription limits aren't available from Claude Code right now"

// FormatUsageReset renders when a limit resets: "in 2d 3h", or "now" once it has.
func FormatUsageReset(reset, now time.Time) string {
	if wait := reset.Sub(now); wait > 0 {
		return "in " + FormatUsageWait(wait)
	}
	return "now"
}

// FormatUsageWait renders 5m, 1h 5m or 2d 3h, rounding down to the unit shown.
func FormatUsageWait(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}
