package code

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"golang.org/x/sync/singleflight"
)

func claudeCodeLocallyDisabled() bool {
	disabled := settings.LoadCode().DisableClaudeCode
	return disabled != nil && *disabled
}

func requireClaudeCode(ctx context.Context, client *parallelworks.Client) error {
	if err := requireClaudeCodePolicy(ctx, client); err != nil {
		return err
	}
	if !claudecode.Installed() {
		return errClaudeNotInstalled()
	}
	return nil
}

func errClaudeNotInstalled() error {
	return problems.ClaudeNotInstalled.New("Claude Code is required; install it on the session host with the official installer or make 'claude' available on the daemon's PATH").WithCause(claudecode.ErrNotInstalled)
}

func requireClaudeCodePolicy(ctx context.Context, client *parallelworks.Client) error {
	if err := managedClaudePolicy(ctx); err != nil {
		return err
	}
	if client == nil {
		return errors.New("connect to the platform to check the organization's Claude Code policy")
	}
	disabled, err := claudeCodeDisabled(ctx, client)
	if err != nil {
		return err
	}
	if disabled {
		return problems.ClaudeDisabled.New("Claude Code is disabled by your organization.")
	}
	return nil
}

// managedClaudePolicy is the machine's own Claude Code setting alone, which costs no call to the platform.
func managedClaudePolicy(context.Context) error {
	if claudeCodeLocallyDisabled() {
		return problems.ClaudeDisabled.New("Claude Code is disabled in managed settings.")
	}
	return nil
}

// claudePolicyAnswers holds each identity's last answer, so a lookup the platform doesn't answer, such as one stalled on
// a dropped connection, keeps that answer rather than failing every Claude turn. It is keyed by IdentityFingerprint
// rather than the platform host, since one daemon can hold clients of several organizations on a host.
var claudePolicyAnswers sync.Map

func claudeCodeDisabled(ctx context.Context, client *parallelworks.Client) (bool, error) {
	identity, named := host.Current().IdentityFingerprint(client)
	lookupCtx, cancel := context.WithTimeout(ctx, orgSettingsTimeout)
	defer cancel()
	config, err := client.GetCodeSettings(lookupCtx)
	// A sign-in's token is read as the request goes out, so a login saved into its context meanwhile was asked instead.
	if after, _ := host.Current().IdentityFingerprint(client); after != identity {
		named = false
	}
	if err == nil {
		disabled := config.Settings.DisableClaudeCode != nil && *config.Settings.DisableClaudeCode
		if named {
			claudePolicyAnswers.Store(identity, disabled)
		}
		return disabled, nil
	}
	if ctx.Err() != nil || platformAnswered(err) {
		return false, err
	}
	if disabled, ok := claudePolicyAnswers.Load(identity); named && ok {
		return disabled.(bool), nil
	}
	return false, fmt.Errorf("could not reach the platform to check the organization's Claude Code policy: %w", err)
}

// platformAnswered reports whether err is the platform's own answer rather than none: a stall, a dropped connection,
// or a failure on its side.
func platformAnswered(err error) bool {
	apiErr, ok := errors.AsType[*parallelworks.APIError](err)
	return ok && apiErr.StatusCode < http.StatusInternalServerError && apiErr.StatusCode != http.StatusTooManyRequests
}

// claudeAccountConfig gives an account config that launches Claude Code only while the org and local policy allow it.
func claudeAccountConfig(client *parallelworks.Client, account string) (claudecode.Config, error) {
	cfg, err := claudecode.AccountConfig(account, false)
	cfg.Policy = claudePolicy(client)
	return cfg, err
}

func (s *appServer) claudePolicy(ctx context.Context) error {
	return requireClaudeCodePolicy(ctx, s.sdkClient())
}

func claudePolicy(client *parallelworks.Client) claudecode.Policy {
	return func(ctx context.Context) error { return requireClaudeCodePolicy(ctx, client) }
}

// claudeUsagePolicyTTL is how long the account picker and its usage reads, two `claude` processes per account, trust the organization's last yes.
const claudeUsagePolicyTTL = 30 * time.Second

// claudeUsagePolicy asks the platform once for the account picker's routes and usage reads; turns and helpers still ask every time.
type claudeUsagePolicy struct {
	client  func() *parallelworks.Client
	now     func() time.Time
	mu      sync.Mutex
	allowed time.Time
	flight  singleflight.Group
}

func newClaudeUsagePolicy(client func() *parallelworks.Client) *claudeUsagePolicy {
	return &claudeUsagePolicy{client: client, now: time.Now}
}

func (p *claudeUsagePolicy) allow(ctx context.Context) error {
	if p.recentlyAllowed() {
		return nil
	}
	answer := p.flight.DoChan("", func() (any, error) {
		if p.recentlyAllowed() {
			return nil, nil
		}
		started := p.now()
		err := requireClaudeCodePolicy(context.WithoutCancel(ctx), p.client())
		p.mu.Lock()
		p.allowed = time.Time{}
		if err == nil {
			p.allowed = started
		}
		p.mu.Unlock()
		return nil, err
	})
	select {
	case result := <-answer:
		return result.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *claudeUsagePolicy) recentlyAllowed() bool {
	p.mu.Lock()
	allowed := p.allowed
	p.mu.Unlock()
	// Wall-clock age, since the monotonic clock stops while the computer sleeps.
	age := p.now().Round(0).Sub(allowed.Round(0))
	return !allowed.IsZero() && age >= 0 && age < claudeUsagePolicyTTL && !claudeCodeLocallyDisabled()
}

// requireClaudeAccounts is requireClaudeCode for the account picker, which polls while usage loads.
func (s *appServer) requireClaudeAccounts(ctx context.Context) error {
	if err := s.claudeUsagePolicy.allow(ctx); err != nil {
		return err
	}
	if !claudecode.Installed() {
		return errClaudeNotInstalled()
	}
	return nil
}

func claudeCodeCommands(ctx context.Context, policy claudecode.Policy, commands []serverapi.SlashCommand) []serverapi.SlashCommand {
	isClaude := func(c serverapi.SlashCommand) bool { return c.Name == "claude-code" }
	if !slices.ContainsFunc(commands, isClaude) || policy(ctx) == nil {
		return commands
	}
	return slices.DeleteFunc(slices.Clone(commands), isClaude)
}
