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

func antigravityModelPreference(c settings.CodeSettings) string {
	if runsOnAntigravity(c.AntigravityModel) {
		return c.AntigravityModel
	}
	if runsOnAntigravity(c.Model) {
		return c.Model
	}
	return ""
}

// launchBackend is the backend a session launched without --backend starts on: its model's, or the remembered one when the launch names neither a model nor an allocation.
func launchBackend(ctx context.Context, client *parallelworks.Client, model, allocation string, c settings.CodeSettings) string {
	if model != "" || allocation != "" {
		return backends.ForModel(model).Name()
	}
	return rememberedBackend(ctx, client, c)
}

// rememberedBackend falls back to native when the remembered backend can no longer run here.
func rememberedBackend(ctx context.Context, client *parallelworks.Client, c settings.CodeSettings) string {
	switch {
	case c.Backend == backendClaudeCode && runtime.GOOS != "windows" && requireClaudeCode(ctx, client) == nil:
		return backendClaudeCode
	case c.Backend == backendACP && antigravityBackend{}.require(ctx, client) == nil:
		return backendACP
	}
	return backendNative
}

// modelPreference is the model a new session on backend starts on.
func modelPreference(backend string, c settings.CodeSettings) string {
	switch backend {
	case backendClaudeCode:
		return claudeModelPreference(c)
	case backendACP:
		return antigravityModelPreference(c)
	}
	return nativeModelPreference(c)
}

func (spec sessionSpec) needsModelAtLaunch(c settings.CodeSettings) bool {
	if spec.resumeId != "" || spec.create.Model != "" || spec.create.Backend == backendClaudeCode || spec.create.Backend == backendACP {
		return false
	}
	if mainAgentDef != nil && mainAgentDef.Model != "" {
		return false
	}
	return nativeModelPreference(c) == ""
}

// SaveLastModel persists the last-used model via the shared settings package.
func SaveLastModel(model string) error {
	switch backends.ForModel(model).Name() {
	case backendClaudeCode:
		return settings.SaveCodeClaudeModel(model)
	case backendACP:
		return settings.SaveCodeAntigravityModel(model)
	}
	return settings.SaveCodeModel(model)
}
