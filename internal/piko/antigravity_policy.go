package piko

import (
	"context"
	"errors"

	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// antigravityLocallyDisabled is the user's own disableAntigravity setting, which no workspace or organization setting turns back on.
func antigravityLocallyDisabled() bool {
	return turnedOn(settings.LoadCode().DisableAntigravity)
}

// requireAntigravity is why Antigravity can't run here now: its policy, then agy itself.
func requireAntigravity(ctx context.Context, client *parallelworks.Client) error {
	if err := requireAntigravityPolicy(ctx, client); err != nil {
		return err
	}
	if err := antigravity.Installed(""); err != nil {
		return errAntigravityNotInstalled(err)
	}
	return nil
}

// requireAntigravityPolicy fails closed: Antigravity runs only once the platform says the organization allows it.
func requireAntigravityPolicy(ctx context.Context, client *parallelworks.Client) error {
	if antigravityLocallyDisabled() {
		return problems.AntigravityDisabled.New("Antigravity is turned off in this computer's piko settings.")
	}
	if client == nil {
		return errors.New("connect to the platform to check the organization's Antigravity policy")
	}
	policy, err := readOrganizationPolicy(ctx, client, "Antigravity")
	if err != nil {
		return err
	}
	if turnedOn(policy.DisableAntigravity) {
		return problems.AntigravityDisabled.New("Antigravity is turned off by your organization.")
	}
	return nil
}
