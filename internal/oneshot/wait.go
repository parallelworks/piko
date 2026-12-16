// Package oneshot manages background waits between goal turns for unattended prompts.
package oneshot

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
)

const (
	defaultWaitCeiling = 10 * time.Minute
	// WaitTick is how often to check background work and how long to wait before announcing it.
	WaitTick = 5 * time.Second
)

// WaitActions queries and stops background work in the session the run follows.
type WaitActions struct {
	Shells       func(context.Context) ([]serverapi.Shell, error)
	Subagents    func(context.Context) ([]serverapi.Subagent, error)
	PauseGoal    func(context.Context)
	StopShell    func(context.Context, string) error
	StopSubagent func(context.Context, string) error
}

// WaitOptions configures the wait and its diagnostics.
type WaitOptions struct {
	Minutes        int // zero uses the default; negative waits indefinitely
	Notice         bool
	Diagnostic     func(string)
	FormatDuration func(time.Duration) string
}

// Wait tracks a -p run's wait between goal turns for background work holding the goal's check.
type Wait struct {
	actions WaitActions
	opts    WaitOptions
	ceiling time.Duration // zero waits however long the work runs
	since   time.Time     // zero while a turn runs
	told    map[string]bool
}

func NewWait(opts WaitOptions, actions WaitActions) *Wait {
	ceiling := defaultWaitCeiling
	switch {
	case opts.Minutes < 0:
		ceiling = 0
	case opts.Minutes > 0:
		ceiling = time.Duration(opts.Minutes) * time.Minute
	}
	return &Wait{actions: actions, opts: opts, ceiling: ceiling, told: map[string]bool{}}
}

func (o *Wait) Start(now time.Time) { o.since = now }
func (o *Wait) Reset()              { o.since = time.Time{} }

// backgroundWork is the session's background commands and agents still running.
type backgroundWork struct {
	shells []serverapi.Shell
	agents []serverapi.Subagent
}

func (w backgroundWork) empty() bool { return len(w.shells)+len(w.agents) == 0 }

func (w backgroundWork) String() string {
	parts := make([]string, 0, len(w.shells)+len(w.agents))
	for _, s := range w.shells {
		parts = append(parts, fmt.Sprintf("command %q", textutil.Clip(s.Command, 60)))
	}
	for _, a := range w.agents {
		parts = append(parts, fmt.Sprintf("agent %q", textutil.Clip(a.Description, 60)))
	}
	return strings.Join(parts, ", ")
}

func (o *Wait) running(ctx context.Context) (backgroundWork, error) {
	shells, err := o.actions.Shells(ctx)
	if err != nil {
		return backgroundWork{}, err
	}
	agents, err := o.actions.Subagents(ctx)
	if err != nil {
		return backgroundWork{}, err
	}
	work := backgroundWork{shells: shells}
	for _, a := range agents {
		if a.Status == serverapi.SubagentRunning {
			work.agents = append(work.agents, a)
		}
	}
	return work, nil
}

// Tick reports whether the wait expired with work still running. If so, it
// pauses the goal and stops the work before returning.
func (o *Wait) Tick(ctx context.Context, now time.Time) (timedOut bool) {
	if o.since.IsZero() {
		return false
	}
	waited := now.Sub(o.since)
	expired := o.ceiling > 0 && waited >= o.ceiling
	if !expired && (!o.opts.Notice || waited < WaitTick) {
		return false
	}
	// Nothing running means the check itself, or a usage limit, holds the next turn.
	work, err := o.running(ctx)
	if err != nil || work.empty() {
		return false
	}
	if !expired {
		o.announce(work)
		return false
	}
	o.opts.Diagnostic(fmt.Sprintf("\nBackground work still running %s after the last turn (%s); stopping it and pausing the goal. Set promptBackgroundWaitMinutes to -1 in code.json to wait indefinitely.\n", o.opts.FormatDuration(o.ceiling), work))
	// Paused first: stopping the work releases the check, which would otherwise start a turn nobody follows.
	o.actions.PauseGoal(ctx)
	for _, s := range work.shells {
		_ = o.actions.StopShell(ctx, s.ID)
	}
	for _, a := range work.agents {
		_ = o.actions.StopSubagent(ctx, a.ID)
	}
	return true
}

// announce says what the run waits on, again only when that work changes.
func (o *Wait) announce(work backgroundWork) {
	fresh := false
	for _, s := range work.shells {
		fresh = fresh || !o.told[s.ID]
		o.told[s.ID] = true
	}
	for _, a := range work.agents {
		fresh = fresh || !o.told[a.ID]
		o.told[a.ID] = true
	}
	if fresh {
		o.opts.Diagnostic(fmt.Sprintf("\nWaiting for background work to finish (%s). Press Ctrl+C to exit now.\n", work))
	}
}
