package code

import "github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"

const backendClaudeCode = "claude-code"

type claudeCodeBackend struct{}

func (claudeCodeBackend) Name() string { return backendClaudeCode }

func (claudeCodeBackend) OwnsModel(model string) bool { return serverapi.IsClaudeModel(model) }
