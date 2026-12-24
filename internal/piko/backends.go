package piko

import (
	"context"
	"errors"

	"github.com/parallelworks/piko/internal/antigravity"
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

// offeringBackend offers only some of the models it owns, depending on the Antigravity account that runs them.
type offeringBackend interface {
	refuseModel(model, antigravityAccount string) error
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
func requireOfferedModel(ctx context.Context, client *parallelworks.Client, model, antigravityAccount string) error {
	if err := requireBackend(ctx, client, model); err != nil {
		return err
	}
	return refuseUnofferedModel(model, antigravityAccount)
}

func refuseUnofferedModel(model, antigravityAccount string) error {
	if offering, ok := backends.ForModel(model).(offeringBackend); ok {
		return offering.refuseModel(model, antigravityAccount)
	}
	return nil
}

// requireModelChange is why a setting on current can't move to model: requireOfferedModel when it changes, requireBackend when it stays.
func requireModelChange(ctx context.Context, client *parallelworks.Client, current, model, antigravityAccount string) error {
	if model == current {
		return requireBackend(ctx, client, model)
	}
	return requireOfferedModel(ctx, client, model, antigravityAccount)
}

// signedOutBackend is the backend that refused a request because its account is signed out, "" for any other failure.
func signedOutBackend(err error) string {
	switch {
	case errors.Is(err, antigravity.ErrSignInRequired):
		return backendACP
	case backend.IsSignInRequired(err):
		return backendClaudeCode
	}
	return ""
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
