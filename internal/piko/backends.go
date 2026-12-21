package piko

import (
	"context"
	"strings"

	"github.com/parallelworks/piko/internal/backend"
	"github.com/parallelworks/piko/serverapi"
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

// besideModel is name as a model of the backend current runs on when it's a bare one, such as sonnet or gemini-4-neon.
func besideModel(current, name string) string {
	if name == "" || strings.Contains(name, "/") {
		return name
	}
	switch {
	case runsOnClaudeCode(current):
		return serverapi.ClaudeModelPrefix + name
	case runsOnAntigravity(current):
		return serverapi.AntigravityModelPrefix + name
	}
	return name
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

// requireBackend is why model's backend can't run here now, or nil when it can.
func requireBackend(ctx context.Context, client *parallelworks.Client, model string) error {
	if available, ok := backends.ForModel(model).(availabilityBackend); ok {
		return available.require(ctx, client)
	}
	return nil
}

// requireOfferedModel is why model can't be chosen here now: its backend can't run, or doesn't offer it. A session already on a model its backend stopped offering still opens, so the user can choose another.
func requireOfferedModel(ctx context.Context, client *parallelworks.Client, model string) error {
	if err := requireBackend(ctx, client, model); err != nil {
		return err
	}
	if offering, ok := backends.ForModel(model).(offeringBackend); ok {
		return offering.refuseModel(model)
	}
	return nil
}

// requireModelChange is why a setting on current can't move to model: requireOfferedModel when it changes, requireBackend when it stays.
func requireModelChange(ctx context.Context, client *parallelworks.Client, current, model string) error {
	if model == current {
		return requireBackend(ctx, client, model)
	}
	return requireOfferedModel(ctx, client, model)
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
