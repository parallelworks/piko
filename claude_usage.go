package code

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/foundation/problem"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// handleClaudeUsage answers from the daemon's usage cache, which the /claude-code panel shares; refresh waits for a new read.
func handleClaudeUsage(ctx context.Context, agent *Agent, refresh bool) (string, error) {
	name := claudecode.AccountName(agent.ClaudeAccount())
	var read claudeUsageRead
	if agent.claudeUsage == nil {
		read = readClaudeAccountUsage(ctx, claudePolicy(agent.currentClient()), name)
	} else {
		read = agent.claudeUsage.usage(ctx, name, refresh)
	}
	origin, local := ctx.Value(skillCommandOriginKey{}).(skillCommandOrigin)
	text, note, err := formatClaudeUsageAnswer(read, time.Now(), !local || origin.remote)
	// A caller with no place for a note gets it printed instead.
	if answer, routed := ctx.Value(commandAnswerKey{}).(*serverapi.CommandResponse); routed {
		answer.Note, answer.Refreshing, answer.Cached = note, read.account.Refreshing, agent.claudeUsage != nil
	} else if note != "" {
		text += "\n\n" + note
	}
	return text, err
}

func formatClaudeUsageAnswer(read claudeUsageRead, now time.Time, remote bool) (text, note string, err error) {
	account := read.account
	if read.err != nil {
		failure := claudeUsageFailure(read.err)
		if !remote {
			failure.Detail = read.err.Error()
		}
		return "", "", failure.WithCause(read.err)
	}
	header := "Claude Code account: " + account.Name
	if account.FetchedAt != nil && now.Sub(*account.FetchedAt) >= claudeUsageFresh {
		header += " · " + serverapi.FormatUsageWait(now.Sub(*account.FetchedAt)) + " ago"
	}
	if account.Refreshing {
		header += " (refreshing)"
	}
	if read.info != nil {
		if text, err := formatClaudeUsage(read.info, relativeReset(now)); err == nil {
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

func formatClaudeUsage(info *claudecode.UsageInfo, resets func(time.Time) string) (string, error) {
	usage := &parallelworks.AiProviderUsage{}
	labels := map[string]string{}
	appendLimit := func(id, label string, percent *float64, reset *time.Time, minutes int64) {
		if percent == nil && reset == nil {
			return
		}
		usage.Limits = append(usage.Limits, parallelworks.AiProviderUsageLimit{ID: id, Kind: "rate_limit", UsedPercent: percent, ResetsAt: reset, WindowMinutes: new(minutes)})
		labels[id] = label
	}
	limits := info.RateLimits
	if limits == nil {
		return "", claudecode.ErrNoUsageLimits
	}
	if len(limits.Limits) > 0 {
		for i, limit := range limits.Limits {
			label, minutes := strings.ReplaceAll(limit.Kind, "_", " "), int64(0)
			switch limit.Kind {
			case "session":
				label, minutes = "5-hour limit", 300
			case "weekly_all":
				label, minutes = "Weekly limit", 10080
			case "weekly_scoped":
				label, minutes = "Weekly scoped limit", 10080
			}
			if limit.Scope != nil && limit.Scope.Model != nil {
				name := limit.Scope.Model.DisplayName
				if name == "" && limit.Scope.Model.ID != nil {
					name = *limit.Scope.Model.ID
				}
				if name != "" {
					label += " (" + name + ")"
				}
			}
			appendLimit(fmt.Sprintf("claude_%s_%d", limit.Kind, i), label, limit.Percent, limit.ResetsAt, minutes)
		}
	} else {
		for _, window := range []struct {
			id, label string
			value     *claudecode.UsageWindow
			minutes   int64
		}{
			{"five_hour", "5-hour limit", limits.FiveHour, 300},
			{"seven_day", "Weekly limit", limits.SevenDay, 10080},
			{"seven_day_opus", "Weekly limit (Opus)", limits.SevenDayOpus, 10080},
			{"seven_day_sonnet", "Weekly limit (Sonnet)", limits.SevenDaySonnet, 10080},
		} {
			if window.value != nil {
				appendLimit(window.id, window.label, window.value.Utilization, window.value.ResetsAt, window.minutes)
			}
		}
		for i, window := range limits.ModelScoped {
			appendLimit(fmt.Sprintf("model_scoped_%d", i), "Weekly limit ("+window.DisplayName+")", window.Utilization, window.ResetsAt, 10080)
		}
	}
	if limits.Spend != nil && limits.Spend.Enabled && limits.Spend.Percent != nil {
		appendLimit("extra_usage", "Extra usage", limits.Spend.Percent, nil, 0)
	} else if limits.ExtraUsage != nil && limits.ExtraUsage.Enabled {
		appendLimit("extra_usage", "Extra usage", limits.ExtraUsage.Utilization, nil, 0)
	}
	if len(usage.Limits) == 0 {
		return "", claudecode.ErrNoUsageLimits
	}
	return formatProviderUsageWithLabels(usage, labels, resets), nil
}
