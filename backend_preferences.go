package code

import (
	"context"
	"runtime"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func nativeModelPreference(c settings.CodeSettings) string {
	if c.Model != "" && backends.ForModel(c.Model).Name() == backendNative {
		return c.Model
	}
	return ""
}
func claudeModelPreference(c settings.CodeSettings) string {
	if runsOnClaudeCode(c.ClaudeModel) {
		return c.ClaudeModel
	}
	if runsOnClaudeCode(c.Model) {
		return c.Model
	}
	return serverapi.ClaudeModelPrefix + "default"
}

// rememberedBackend falls back to native when Claude Code can no longer run here.
func rememberedBackend(ctx context.Context, client *parallelworks.Client, c settings.CodeSettings) string {
	if c.Backend != backendClaudeCode || runtime.GOOS == "windows" || requireClaudeCode(ctx, client) != nil {
		return backendNative
	}
	return backendClaudeCode
}

func (spec sessionSpec) needsModelAtLaunch(c settings.CodeSettings) bool {
	if spec.resumeId != "" || spec.create.Model != "" || spec.create.Backend == backendClaudeCode {
		return false
	}
	if mainAgentDef != nil && mainAgentDef.Model != "" {
		return false
	}
	return nativeModelPreference(c) == ""
}
