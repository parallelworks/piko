package piko

import "github.com/parallelworks/piko/serverapi"

const backendClaudeCode = "claude-code"

type claudeCodeBackend struct{}

func (claudeCodeBackend) Name() string { return backendClaudeCode }

func (claudeCodeBackend) OwnsModel(model string) bool { return serverapi.IsClaudeModel(model) }
