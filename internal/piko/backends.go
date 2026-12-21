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

// offeringBackend offers only some of the models it owns.
type offeringBackend interface {
	refuseModel(model string) error
}

var (
	_ availabilityBackend = claudeCodeBackend{}
	_ availabilityBackend = antigravityBackend{}
	_ offeringBackend     = antigravityBackend{}
)

// requireBackend is why model's backend can't run here now, or can't run model, or nil when it can.
func requireBackend(ctx context.Context, client *parallelworks.Client, model string) error {
	b := backends.ForModel(model)
	if available, ok := b.(availabilityBackend); ok {
		if err := available.require(ctx, client); err != nil {
			return err
		}
	}
	if offering, ok := b.(offeringBackend); ok {
		return offering.refuseModel(model)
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
