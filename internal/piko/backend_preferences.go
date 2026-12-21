package piko

import (
	"context"
	"runtime"

	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func nativeModelPreference(c settings.CodeSettings) string {
	if c.Model != "" && backends.ForModel(c.Model).Name() == backendNative {
		return c.Model
	}
	return ""
}

// claudeModelPreference is the Claude model the user last chose, or empty for the one Claude Code recommends.
func claudeModelPreference(c settings.CodeSettings) string {
	model := c.ClaudeModel
	if !runsOnClaudeCode(model) {
		model = c.Model
	}
	if !runsOnClaudeCode(model) || model == claudeCodeDefaultModel {
		return ""
	}
	return model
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
