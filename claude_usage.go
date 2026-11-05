package code

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func handleClaudeUsage(ctx context.Context, client *parallelworks.Client, account string) (string, error) {
	cfg, err := claudeAccountConfig(client, account, false)
	if err != nil {
		return "", err
	}
	info, err := claudecode.GetUsage(ctx, cfg)
	if err != nil {
		return "", err
	}
	text, err := formatClaudeUsage(info, time.Local)
	return "Claude Code account: " + claudecode.AccountName(account) + "\n\n" + text, err
}

func formatClaudeUsage(info *claudecode.UsageInfo, location *time.Location) (string, error) {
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
		return "", errors.New("Claude Code did not report subscription usage limits")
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
		return "", errors.New("Claude Code did not report subscription usage limits; try /usage again later")
	}
	return formatProviderUsageWithLabels(usage, location, labels), nil
}
