package piko

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/claudeusage"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// claudeUsageCache keeps the daemon cache opaque in AgentConfig.
type claudeUsageCache struct{ cache *claudeusage.Cache }

// handleClaudeUsage answers from the daemon's usage cache, which the /claude-code panel shares; refresh waits for a new read.
func handleClaudeUsage(ctx context.Context, agent *Agent, refresh bool) (string, error) {
	name := claudecode.AccountName(agent.ClaudeAccount())
	var read claudeusage.Read
	if agent.claudeUsage == nil {
		read = readClaudeAccountUsage(ctx, claudePolicy(agent.currentClient()), name)
	} else {
		read = agent.claudeUsage.cache.Usage(ctx, name, refresh)
	}
	origin, local := ctx.Value(skillCommandOriginKey{}).(skillCommandOrigin)
	text, note, err := formatClaudeUsageAnswer(read, time.Now(), !local || origin.remote)
	// A caller with no place for a note gets it printed instead.
	if answer := commandAnswer(ctx); answer != nil {
		answer.Note, answer.Refreshing, answer.Cached = note, read.Account.Refreshing, agent.claudeUsage != nil
		if err == nil {
			answer.Usage = claudeUsageReport(read)
		}
	} else if note != "" {
		text += "\n\n" + note
	}
	return text, err
}

func formatClaudeUsageAnswer(read claudeusage.Read, now time.Time, remote bool) (text, note string, err error) {
	account := read.Account
	if read.Err != nil {
		failure := claudeUsageFailure(read.Err)
		if !remote {
			failure.Detail = read.Err.Error()
		}
		return "", "", failure.WithCause(read.Err)
	}
	header := "Claude Code account: " + account.Name
	if account.FetchedAt != nil && now.Sub(*account.FetchedAt) >= claudeusage.FreshFor {
		header += " · " + serverapi.FormatUsageWait(now.Sub(*account.FetchedAt)) + " ago"
	}
	if account.Refreshing {
		header += " (refreshing)"
	}
	if read.Info != nil {
		if text, err := formatClaudeUsage(read.Info, relativeReset(now)); err == nil {
			return header + "\n\n" + text, "", nil
		}
	}
	return header, serverapi.ClaudeUsageLimitsUnavailable, nil
}

var claudeUsageFailures = map[problem.Code]string{
	problems.ClaudeSignInRequired.Code:   msgClaudeSignInRequired,
	problems.ClaudeNotInstalled.Code:     "Claude Code is not installed on this computer",
	problems.ClaudeTimedOut.Code:         "Claude Code did not answer in time; try again",
	problems.ClaudeUpdateRequired.Code:   "this Claude Code version cannot report subscription usage; update Claude Code on this computer",
	problems.ClaudeUsageUnavailable.Code: "Claude Code could not report this account's usage; try again later",
}

// claudeUsageFailure's detail is fixed per class, since Claude Code's output can quote files and credentials.
func claudeUsageFailure(err error) *problem.Problem {
	var failure *problem.Type
	switch {
	case errors.Is(err, claudecode.ErrSignInRequired):
		failure = problems.ClaudeSignInRequired
	case errors.Is(err, claudecode.ErrNotInstalled):
		failure = problems.ClaudeNotInstalled
	case errors.Is(err, claudecode.ErrTimedOut), errors.Is(err, context.DeadlineExceeded):
		failure = problems.ClaudeTimedOut
	case errors.Is(err, claudecode.ErrUsageUnsupported):
		failure = problems.ClaudeUpdateRequired
	default:
		failure = problems.ClaudeUsageUnavailable
	}
	return failure.New(claudeUsageFailures[failure.Code])
}

// claudeUsageFailureDetail is a class's fixed message; an unknown code gets the generic one.
func claudeUsageFailureDetail(code problem.Code) string {
	if detail, ok := claudeUsageFailures[code]; ok {
		return detail
	}
	return claudeUsageFailures[problems.ClaudeUsageUnavailable.Code]
}

type commandAnswerKey struct{}

// withCommandAnswer gives a command run a place to leave what its route answers apart from the output.
func withCommandAnswer(ctx context.Context) (context.Context, *serverapi.CommandResponse) {
	answer := new(serverapi.CommandResponse)
	return context.WithValue(ctx, commandAnswerKey{}, answer), answer
}

// commandAnswer is the answer withCommandAnswer set up, nil when the caller has none.
func commandAnswer(ctx context.Context) *serverapi.CommandResponse {
	answer, _ := ctx.Value(commandAnswerKey{}).(*serverapi.CommandResponse)
	return answer
}

// claudeUsageReport is an account's limits as data, with none while Claude Code reports none.
func claudeUsageReport(read claudeusage.Read) *serverapi.ProviderUsage {
	report := &serverapi.ProviderUsage{Account: read.Account.Name, Plan: read.Account.Plan, FetchedAt: read.Account.FetchedAt, Limits: []serverapi.UsageLimit{}}
	if read.Info != nil {
		if usage, named, err := claudeProviderUsage(read.Info); err == nil {
			report.Limits = usageLimits(usage, named)
		}
	}
	return report
}

// usageLimits is a provider's limits as data, Claude Code's named as piko names them.
func usageLimits(usage *parallelworks.AiProviderUsage, claude map[string]claudeLimit) []serverapi.UsageLimit {
	limits := make([]serverapi.UsageLimit, 0, len(usage.Limits))
	for _, l := range usage.Limits {
		c := claude[l.ID]
		limit := serverapi.UsageLimit{ID: l.ID, Kind: c.kind, Model: c.model, UsedPercent: l.UsedPercent, Used: l.Used, Limit: l.Limit, Remaining: l.Remaining, ResetsAt: l.ResetsAt}
		if l.WindowMinutes != nil {
			limit.WindowMinutes = *l.WindowMinutes
		}
		switch {
		case claude == nil:
			limit.Name = providerLimitName(l)
		case c.kind == "" && limit.WindowMinutes == 0:
			limit.Name = c.label
		}
		if l.Unit != nil {
			limit.Unit = *l.Unit
		}
		limits = append(limits, limit)
	}
	return limits
}

func formatClaudeUsage(info *claudecode.UsageInfo, resets func(time.Time) string) (string, error) {
	usage, limits, err := claudeProviderUsage(info)
	if err != nil {
		return "", err
	}
	labels := make(map[string]string, len(limits))
	for id, l := range limits {
		labels[id] = l.label
		if l.model != "" {
			labels[id] += " (" + l.model + ")"
		}
	}
	return formatProviderUsageWithLabels(usage, labels, resets), nil
}

// claudeLimit is how piko names one of Claude Code's limits.
type claudeLimit struct {
	label, model, kind string
}

// claudeProviderUsage puts Claude Code's limits in a provider's shape, with how piko names each.
func claudeProviderUsage(info *claudecode.UsageInfo) (*parallelworks.AiProviderUsage, map[string]claudeLimit, error) {
	usage, named := &parallelworks.AiProviderUsage{}, map[string]claudeLimit{}
	appendLimit := func(id string, name claudeLimit, percent *float64, reset *time.Time, minutes int64) {
		if percent == nil && reset == nil {
			return
		}
		usage.Limits = append(usage.Limits, parallelworks.AiProviderUsageLimit{ID: id, Kind: "rate_limit", UsedPercent: percent, ResetsAt: reset, WindowMinutes: new(minutes)})
		named[id] = name
	}
	limits := info.RateLimits
	if limits == nil {
		return nil, nil, claudecode.ErrNoUsageLimits
	}
	if len(limits.Limits) > 0 {
		for i, limit := range limits.Limits {
			name, minutes := claudeLimit{label: strings.ReplaceAll(limit.Kind, "_", " ")}, int64(0)
			switch limit.Kind {
			case "session":
				name.label, minutes = "5-hour limit", 300
			case "weekly_all":
				name.label, minutes = "Weekly limit", 10080
			case "weekly_scoped":
				name, minutes = claudeLimit{label: "Weekly scoped limit", kind: "weekly_scoped"}, 10080
			}
			if limit.Scope != nil && limit.Scope.Model != nil {
				name.model = limit.Scope.Model.DisplayName
				if name.model == "" && limit.Scope.Model.ID != nil {
					name.model = *limit.Scope.Model.ID
				}
			}
			appendLimit(fmt.Sprintf("claude_%s_%d", limit.Kind, i), name, limit.Percent, limit.ResetsAt, minutes)
		}
	} else {
		for _, window := range []struct {
			id, model string
			value     *claudecode.UsageWindow
			minutes   int64
		}{
			{"five_hour", "", limits.FiveHour, 300},
			{"seven_day", "", limits.SevenDay, 10080},
			{"seven_day_opus", "Opus", limits.SevenDayOpus, 10080},
			{"seven_day_sonnet", "Sonnet", limits.SevenDaySonnet, 10080},
		} {
			if window.value != nil {
				label := "Weekly limit"
				if window.minutes == 300 {
					label = "5-hour limit"
				}
				appendLimit(window.id, claudeLimit{label: label, model: window.model}, window.value.Utilization, window.value.ResetsAt, window.minutes)
			}
		}
		for i, window := range limits.ModelScoped {
			appendLimit(fmt.Sprintf("model_scoped_%d", i), claudeLimit{label: "Weekly limit", model: window.DisplayName}, window.Utilization, window.ResetsAt, 10080)
		}
	}
	extra := claudeLimit{label: "Extra usage", kind: "extra_usage"}
	if limits.Spend != nil && limits.Spend.Enabled && limits.Spend.Percent != nil {
		appendLimit("extra_usage", extra, limits.Spend.Percent, nil, 0)
	} else if limits.ExtraUsage != nil && limits.ExtraUsage.Enabled {
		appendLimit("extra_usage", extra, limits.ExtraUsage.Utilization, nil, 0)
	}
	if len(usage.Limits) == 0 {
		return nil, nil, claudecode.ErrNoUsageLimits
	}
	return usage, named, nil
}
