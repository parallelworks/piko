package code

import "github.com/parallelworks/core/cmd/cli/settings"

func nativeModelPreference(c settings.CodeSettings) string {
	if c.Model != "" && !isClaudeModel(c.Model) {
		return c.Model
	}
	return ""
}
func claudeModelPreference(c settings.CodeSettings) string {
	if isClaudeModel(c.ClaudeModel) {
		return c.ClaudeModel
	}
	if isClaudeModel(c.Model) {
		return c.Model
	}
	return claudeModelPrefix + "default"
}

func (spec sessionSpec) needsModelAtLaunch(c settings.CodeSettings) bool {
	if spec.resumeId != "" || spec.create.Model != "" || spec.create.Backend == "claude-code" {
		return false
	}
	if mainAgentDef != nil && mainAgentDef.Model != "" {
		return false
	}
	return nativeModelPreference(c) == ""
}
