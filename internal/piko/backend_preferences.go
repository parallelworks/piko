package piko

import (
	"context"
	"runtime"

	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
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

func antigravityModelPreference(c settings.CodeSettings) string {
	if runsOnAntigravity(c.AntigravityModel) {
		return c.AntigravityModel
	}
	if runsOnAntigravity(c.Model) {
		return c.Model
	}
	return serverapi.AntigravityModelPrefix + "default"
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
