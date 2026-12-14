// Package cronspec calculates when fixed cron tasks run, without session state or a clock.
package cronspec

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type field struct {
	any    bool
	values map[int]bool
}

// Schedule is a parsed five-field cron expression.
type Schedule struct{ minute, hour, dom, month, dow field }

func Parse(expr string) (Schedule, error) {
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return Schedule{}, errors.New("cron expression must have exactly five fields: minute hour day-of-month month day-of-week")
	}
	bounds := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	fields := make([]field, 5)
	for i, p := range parts {
		f, err := parseField(p, bounds[i][0], bounds[i][1], i == 4)
		if err != nil {
			return Schedule{}, fmt.Errorf("invalid cron field %q: %w", p, err)
		}
		fields[i] = f
	}
	return Schedule{fields[0], fields[1], fields[2], fields[3], fields[4]}, nil
}

func parseField(text string, min, max int, sunday bool) (field, error) {
	f := field{any: text == "*", values: map[int]bool{}}
	if text == "" {
		return f, errors.New("empty field")
	}
	for item := range strings.SplitSeq(text, ",") {
		if item == "" {
			return f, errors.New("empty list item")
		}
		base, stepText, stepped := strings.Cut(item, "/")
		step := 1
		if stepped {
			if strings.Contains(stepText, "/") || stepText == "" {
				return f, errors.New("invalid step")
			}
			var err error
			step, err = strconv.Atoi(stepText)
			if err != nil || step <= 0 {
				return f, errors.New("step must be a positive integer")
			}
		}
		lo, hi := min, max
		switch {
		case base == "*":
		case strings.Contains(base, "-"):
			a, b, ok := strings.Cut(base, "-")
			if !ok || strings.Contains(b, "-") {
				return f, errors.New("invalid range")
			}
			var err error
			lo, err = strconv.Atoi(a)
			if err != nil {
				return f, errors.New("values must be integers")
			}
			hi, err = strconv.Atoi(b)
			if err != nil {
				return f, errors.New("values must be integers")
			}
			if lo > hi {
				return f, errors.New("range start exceeds end")
			}
		default:
			if stepped {
				return f, errors.New("steps require a wildcard or range")
			}
			v, err := strconv.Atoi(base)
			if err != nil {
				return f, errors.New("values must be integers")
			}
			lo, hi = v, v
		}
		if lo < min || hi > max {
			return f, fmt.Errorf("value must be between %d and %d", min, max)
		}
		for v := lo; v <= hi; v += step {
			if sunday && v == 7 {
				f.values[0] = true
			} else {
				f.values[v] = true
			}
		}
	}
	return f, nil
}

func (s Schedule) matches(t time.Time) bool {
	dom, dow := s.dom.values[t.Day()], s.dow.values[int(t.Weekday())]
	day := dom || dow
	if s.dom.any {
		day = dow
	}
	if s.dow.any {
		day = dom
	}
	if s.dom.any && s.dow.any {
		day = true
	}
	return s.minute.values[t.Minute()] && s.hour.values[t.Hour()] && s.month.values[int(t.Month())] && day
}

// Next returns the first matching minute strictly later than t in its location,
// or the zero time if no minute matches in the eight-year search window.
func (s Schedule) Next(t time.Time) time.Time {
	t = t.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(8, 0, 0)
	for !t.After(limit) {
		if s.matches(t) {
			return t
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}
}

// Jitter returns a stable offset for a task ID. Recurring tasks run late by
// at most half the interval to the following occurrence, capped at 30 minutes.
// One-shot tasks on the hour or half hour may run up to 90 seconds early.
func Jitter(id string, recurring bool, scheduled, following time.Time) time.Duration {
	sum := sha256.Sum256([]byte(id))
	value := binary.BigEndian.Uint64(sum[:8])
	if !recurring {
		if scheduled.Minute() != 0 && scheduled.Minute() != 30 {
			return 0
		}
		return -time.Duration(value%91) * time.Second
	}
	maximum := 30 * time.Minute
	if !following.IsZero() {
		interval := following.Sub(scheduled)
		if interval > 0 && interval < time.Hour {
			maximum = interval / 2
		}
	}
	return time.Duration(value % uint64(maximum+1))
}
