package piko

import (
	"context"

	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const backendClaudeCode = "claude-code"

type claudeCodeBackend struct{}

func (claudeCodeBackend) Name() string { return backendClaudeCode }

func (claudeCodeBackend) OwnsModel(model string) bool { return serverapi.IsClaudeModel(model) }

func (claudeCodeBackend) require(ctx context.Context, client *parallelworks.Client) error {
	return requireClaudeCode(ctx, client)
}
