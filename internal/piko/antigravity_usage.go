package piko

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/accountusage"
	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/internal/backend"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

type antigravityUsageRead struct {
	account serverapi.AntigravityAccount
	err     error
}

// antigravityUsageCache is the daemon's cache of what the plans of the computer's Antigravity accounts have left.
type antigravityUsageCache struct {
	rows *accountusage.Cache[antigravityUsageRead]
}

func newAntigravityUsageCache(ctx context.Context, policy func(context.Context) error) *antigravityUsageCache {
	return &antigravityUsageCache{rows: accountusage.New(ctx, accountusage.Source[antigravityUsageRead]{
		Fetch: func(ctx context.Context, name string) antigravityUsageRead {
			return readAntigravityAccountUsage(ctx, policy, name)
		},
		Pending: func(name string) antigravityUsageRead {
			return antigravityUsageRead{account: serverapi.AntigravityAccount{Name: name}}
		},
		Failed: func(name string, err error) antigravityUsageRead {
			return antigravityUsageRead{account: serverapi.AntigravityAccount{Name: name}, err: err}
		},
		Err:       func(read antigravityUsageRead) error { return read.err },
		SignIn:    backend.IsSignInRequired,
		PassReset: passAntigravityResets,
	}, time.Now)}
}

// passAntigravityResets shows a limit whose window has reset since it was read as unused.
func passAntigravityResets(read antigravityUsageRead, now time.Time) (antigravityUsageRead, time.Time) {
	var reset time.Time
	limits := slices.Clone(read.account.Limits)
	for i, limit := range limits {
		if limit.ResetsAt == nil || limit.ResetsAt.After(now) {
			continue
		}
		if limit.ResetsAt.After(reset) {
			reset = *limit.ResetsAt
		}
		limits[i].UsedPercent, limits[i].ResetsAt = new(0.0), nil
	}
	if !reset.IsZero() {
		read.account.Limits = limits
	}
	return read, reset
}

func readAntigravityAccountUsage(ctx context.Context, policy func(context.Context) error, name string) antigravityUsageRead {
	read := antigravityUsageRead{account: serverapi.AntigravityAccount{Name: name}}
	if read.err = policy(ctx); read.err != nil {
		return read
	}
	ctx, end, ok := antigravityReads.start(ctx, name)
	if !ok {
		read.err = problems.AntigravityAccountInUse.New("Antigravity account " + name + " is signing in or being removed; try again once that is done")
		return read
	}
	defer end()
	cfg, err := antigravityConfig(name)
	if err != nil {
		read.err = err
		return read
	}
	read.account.Email, read.err = antigravity.SignedIn(ctx, cfg)
	if read.err != nil {
		read.account.SignInRequired = errors.Is(read.err, antigravity.ErrSignInRequired)
		return read
	}
	models := antigravityModels.forAccount(name)
	read.account.Plan = cmp.Or(antigravity.Plan(cfg), models.listedPlan())
	var plan sync.WaitGroup
	if read.account.Plan == "" {
		// agy names the plan of a login in the system keyring only to a conversation, which listing the models starts.
		plan.Go(func() { _, _ = models.load(ctx, false) })
	}
	limits, err := antigravity.Usage(ctx, cfg)
	plan.Wait()
	read.account.Plan = cmp.Or(read.account.Plan, models.listedPlan())
	if err != nil {
		read.err = err
		read.account.SignInRequired = errors.Is(err, antigravity.ErrSignInRequired)
		return read
	}
	for _, limit := range limits {
		read.account.Limits = append(read.account.Limits, serverapi.AntigravityLimit{
			ID: limit.ID, Models: limit.Group, WindowMinutes: antigravityWindowMinutes[limit.Window], UsedPercent: limit.UsedPercent, ResetsAt: limit.ResetsAt,
		})
	}
	return read
}

var antigravityWindowMinutes = map[string]int64{"5h": 5 * 60, "weekly": 7 * 24 * 60}

const msgAntigravityUsageUnavailable = "Antigravity could not report this account's usage; try again later"

// antigravityUsageFailure's detail is fixed per class, since agy's output can quote files and credentials.
func antigravityUsageFailure(err error) *problem.Problem {
	if known, ok := errors.AsType[*problem.Problem](err); ok {
		return known
	}
	switch {
	case backend.IsSignInRequired(err):
		return problems.AntigravitySignInRequired.New(msgAntigravitySignInRequired)
	case errors.Is(err, antigravity.ErrNotInstalled):
		return problems.AntigravityNotInstalled.New("The Antigravity CLI (agy) isn't installed on this computer.")
	}
	return problems.AntigravityUsageUnavailable.New(msgAntigravityUsageUnavailable)
}

// datedAntigravityAccount is a cached row as a client reads it: a remote one gets a failure's fixed message, never agy's output.
func datedAntigravityAccount(row accountusage.Row[antigravityUsageRead], remote bool) serverapi.AntigravityAccount {
	account := row.Read.account
	account.Refreshing = row.Refreshing
	if !row.FetchedAt.IsZero() {
		account.FetchedAt = new(row.FetchedAt)
	}
	if row.Read.err != nil {
		failure := antigravityUsageFailure(row.Read.err)
		account.Error, account.ErrorCode = row.Read.err.Error(), string(failure.Code)
		if remote {
			account.Error = failure.Detail
		}
	}
	return account
}

// handleAntigravityUsage answers from the daemon's usage cache, which the account panel shares; refresh waits for a new read.
func handleAntigravityUsage(ctx context.Context, agent *Agent, refresh bool) (string, error) {
	if err := requireAntigravity(ctx, agent.currentClient()); err != nil {
		return "", err
	}
	name := agent.AntigravityAccount()
	var row accountusage.Row[antigravityUsageRead]
	if agent.antigravityUsage == nil {
		row.Read = readAntigravityAccountUsage(ctx, func(context.Context) error { return nil }, name)
		row.FetchedAt = time.Now()
	} else {
		row = agent.antigravityUsage.rows.Usage(ctx, name, refresh)
	}
	if err := row.Read.err; err != nil {
		origin, local := ctx.Value(skillCommandOriginKey{}).(skillCommandOrigin)
		failure := antigravityUsageFailure(err)
		if local && !origin.remote && failure.Code == problems.AntigravityUsageUnavailable.Code {
			failure.Detail = err.Error()
		}
		return "", failure.WithCause(err)
	}
	account := datedAntigravityAccount(row, false)
	usage, labels := antigravityProviderUsage(account)
	if answer := commandAnswer(ctx); answer != nil {
		answer.Refreshing, answer.Cached = account.Refreshing, agent.antigravityUsage != nil
		answer.Usage = antigravityUsageReport(account)
	}
	now := time.Now()
	header := "Antigravity account: " + account.Name
	if account.Email != "" {
		header += " (" + account.Email + ")"
	}
	if now.Sub(row.FetchedAt) >= accountusage.FreshFor {
		header += " · " + serverapi.FormatUsageWait(now.Sub(row.FetchedAt)) + " ago"
	}
	if account.Refreshing {
		header += " (refreshing)"
	}
	return header + "\n\n" + formatProviderUsageWithLabels(usage, labels, relativeReset(now)), nil
}

// antigravityProviderUsage puts an account's limits in a provider's shape, each labelled with the models it covers.
func antigravityProviderUsage(account serverapi.AntigravityAccount) (*parallelworks.AiProviderUsage, map[string]string) {
	usage, labels := &parallelworks.AiProviderUsage{}, map[string]string{}
	if account.Plan != "" {
		usage.Plan = new(account.Plan)
	}
	for _, limit := range account.Limits {
		shown := parallelworks.AiProviderUsageLimit{ID: limit.ID, UsedPercent: limit.UsedPercent, ResetsAt: limit.ResetsAt}
		if limit.WindowMinutes != 0 {
			shown.WindowMinutes = new(limit.WindowMinutes)
		}
		usage.Limits = append(usage.Limits, shown)
		labels[limit.ID] = strings.TrimSuffix(providerUsageWindowLabel(shown)+" ("+limit.Models+")", " ()")
	}
	return usage, labels
}

func antigravityUsageReport(account serverapi.AntigravityAccount) *serverapi.ProviderUsage {
	report := &serverapi.ProviderUsage{Account: account.Name, Plan: account.Plan, FetchedAt: account.FetchedAt, Limits: []serverapi.UsageLimit{}}
	for _, limit := range account.Limits {
		report.Limits = append(report.Limits, serverapi.UsageLimit{ID: limit.ID, Model: limit.Models, WindowMinutes: limit.WindowMinutes, UsedPercent: limit.UsedPercent, ResetsAt: limit.ResetsAt})
	}
	return report
}
