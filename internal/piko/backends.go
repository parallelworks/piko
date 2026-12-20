package piko

import (
	"context"

	"github.com/parallelworks/piko/internal/backend"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const backendNative = "native"

type nativeBackend struct{}

func (nativeBackend) Name() string { return backendNative }

func (nativeBackend) OwnsModel(string) bool { return true }

var backends, errBackends = backend.NewRegistry(nativeBackend{}, claudeCodeBackend{}, antigravityBackend{})

func runsOnClaudeCode(model string) bool {
	return backends.ForModel(model).Name() == backendClaudeCode
}

func runsOnAntigravity(model string) bool {
	return backends.ForModel(model).Name() == backendACP
}

// runsExternally reports a model whose agent loop is another program on this computer, which brings its own models and account and draws on no ACTIVATE allocation.
func runsExternally(model string) bool {
	return backends.ForModel(model).Name() != backendNative
}

// availabilityBackend can be unavailable on this computer or to this user.
type availabilityBackend interface {
	require(ctx context.Context, client *parallelworks.Client) error
}

var (
	_ availabilityBackend = claudeCodeBackend{}
	_ availabilityBackend = antigravityBackend{}
)

// requireBackend is why model's backend can't run here now, or nil when it can.
func requireBackend(ctx context.Context, client *parallelworks.Client, model string) error {
	if b, ok := backends.ForModel(model).(availabilityBackend); ok {
		return b.require(ctx, client)
	}
	return nil
}

func registeredBackends[T any]() []T {
	var all []T
	for _, name := range backends.Names() {
		if b, ok := backends.ForName(name); ok {
			if t, ok := b.(T); ok {
				all = append(all, t)
			}
		}
	}
	return all
}
