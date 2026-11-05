package code

import (
	"context"
	"runtime"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func nativeModelPreference(c settings.CodeSettings) string {
	if c.Model != "" && !serverapi.IsClaudeModel(c.Model) {
		return c.Model
	}
	return ""
}
func claudeModelPreference(c settings.CodeSettings) string {
	if serverapi.IsClaudeModel(c.ClaudeModel) {
		return c.ClaudeModel
	}
	if serverapi.IsClaudeModel(c.Model) {
		return c.Model
	}
	return serverapi.ClaudeModelPrefix + "default"
}

// rememberedBackend falls back to native when Claude Code can no longer run here.
func rememberedBackend(ctx context.Context, client *parallelworks.Client, c settings.CodeSettings) string {
	if c.Backend != "claude-code" || runtime.GOOS == "windows" || requireClaudeCode(ctx, client) != nil {
		return "native"
	}
	return "claude-code"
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
