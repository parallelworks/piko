package code

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
	parallelworks "github.com/parallelworks/sdk/go/v7"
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
	if claudeCodeLocallyDisabled() {
		return problems.ClaudeDisabled.New("Claude Code is disabled in managed settings.")
	}
	if client == nil {
		return errors.New("connect to the platform to check the organization's Claude Code policy")
	}
	ctx, cancel := context.WithTimeout(ctx, orgSettingsTimeout)
	defer cancel()
	config, err := client.GetCodeSettings(ctx)
	if err != nil {
		return err
	}
	if disabled := config.Settings.DisableClaudeCode; disabled != nil && *disabled {
		return problems.ClaudeDisabled.New("Claude Code is disabled by your organization.")
	}
	return nil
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

func claudeCodeCommands(ctx context.Context, client *parallelworks.Client, commands []serverapi.SlashCommand) []serverapi.SlashCommand {
	isClaude := func(c serverapi.SlashCommand) bool { return c.Name == "claude-code" }
	if !slices.ContainsFunc(commands, isClaude) || requireClaudeCodePolicy(ctx, client) == nil {
		return commands
	}
	return slices.DeleteFunc(slices.Clone(commands), isClaude)
}
