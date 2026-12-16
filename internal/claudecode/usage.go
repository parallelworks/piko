package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type UsageWindow struct {
	Utilization *float64   `json:"utilization"`
	ResetsAt    *time.Time `json:"resets_at"`
}

type UsageLimit struct {
	Kind     string     `json:"kind"`
	Group    string     `json:"group"`
	Percent  *float64   `json:"percent"`
	ResetsAt *time.Time `json:"resets_at"`
	Scope    *struct {
		Model *struct {
			ID          *string `json:"id"`
			DisplayName string  `json:"display_name"`
		} `json:"model"`
	} `json:"scope"`
}

type UsageInfo struct {
	SubscriptionType    string `json:"subscription_type"`
	RateLimitsAvailable *bool  `json:"rate_limits_available"`
	RateLimits          *struct {
		Limits         []UsageLimit `json:"limits"`
		FiveHour       *UsageWindow `json:"five_hour"`
		SevenDay       *UsageWindow `json:"seven_day"`
		SevenDayOpus   *UsageWindow `json:"seven_day_opus"`
		SevenDaySonnet *UsageWindow `json:"seven_day_sonnet"`
		ModelScoped    []struct {
			DisplayName string `json:"display_name"`
			UsageWindow
		} `json:"model_scoped"`
		ExtraUsage *struct {
			Enabled     bool     `json:"is_enabled"`
			Utilization *float64 `json:"utilization"`
		} `json:"extra_usage"`
		Spend *struct {
			Enabled bool     `json:"enabled"`
			Percent *float64 `json:"percent"`
		} `json:"spend"`
	} `json:"rate_limits"`
}

// ErrNoUsageLimits is Claude Code answering that limits are available but sending none, which it does now and then for an account it reports limits for on the next read.
var ErrNoUsageLimits = errors.New("Claude Code returned no subscription limits this time")

var ErrUsageUnsupported = errors.New("this Claude Code version cannot report subscription usage")

// classedError keeps a message that names what failed while errors.Is still finds its class.
type classedError struct {
	error
	class error
}

func (e classedError) Is(target error) bool { return target == e.class }
func (e classedError) Unwrap() error        { return e.error }

func GetUsage(ctx context.Context, cfg Config) (*UsageInfo, error) {
	data, err := metadataRequest(ctx, cfg, map[string]any{"subtype": "get_usage", "skip_behaviors": true})
	if err != nil {
		if failure, ok := errors.AsType[*controlError](err); ok && (strings.Contains(strings.ToLower(failure.message), "unsupported") || strings.Contains(strings.ToLower(failure.message), "unknown")) {
			return nil, classedError{fmt.Errorf("this Claude Code version cannot report subscription usage; update Claude Code and try /usage again: %w", err), ErrUsageUnsupported}
		}
		return nil, err
	}
	var usage UsageInfo
	if err := json.Unmarshal(data, &usage); err != nil {
		return nil, classedError{fmt.Errorf("Claude Code returned an unsupported usage response; update Claude Code and try /usage again: %w", err), ErrUsageUnsupported}
	}
	if usage.RateLimitsAvailable == nil {
		return nil, classedError{errors.New("Claude Code returned an unsupported usage response; update Claude Code and try /usage again"), ErrUsageUnsupported}
	}
	if *usage.RateLimitsAvailable && usage.RateLimits == nil {
		return nil, ErrNoUsageLimits
	}
	if !*usage.RateLimitsAvailable {
		return nil, errors.New("Claude Code could not retrieve subscription limits; check 'claude auth status' on the session host or try /usage again later")
	}
	return &usage, nil
}
