package code

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
)

const (
	// oneShotWaitCeiling is how long a -p run waits on background work after its
	// last turn before stopping it, Claude Code's print-mode default.
	oneShotWaitCeiling = 10 * time.Minute
	// oneShotWaitTick is how often a waiting run looks at the work, and how long
	// it waits before saying what it waits on.
	oneShotWaitTick = 5 * time.Second
)

// oneShotWait is a -p run's wait, between its goal's turns, on background work
// that holds the goal's check. The daemon would wait on it however long it runs,
// and a run nobody can answer would wait with it.
type oneShotWait struct {
	conn    *daemonConn
	id      string
	ceiling time.Duration // zero waits however long the work runs
	notice  bool          // say on stderr what the run waits on
	since   time.Time     // when the run began waiting; zero while a turn runs
	told    map[string]bool
	out     *oneShotProgress
}

func newOneShotWait(conn *daemonConn, id string, minutes int, notice bool, out *oneShotProgress) *oneShotWait {
	ceiling := oneShotWaitCeiling
	switch {
	case minutes < 0:
		ceiling = 0
	case minutes > 0:
		ceiling = time.Duration(minutes) * time.Minute
	}
	return &oneShotWait{conn: conn, id: id, ceiling: ceiling, notice: notice, told: map[string]bool{}, out: out}
}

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

func (o *oneShotWait) running(ctx context.Context) (backgroundWork, error) {
	shells, err := o.conn.shells(ctx, o.id)
	if err != nil {
		return backgroundWork{}, err
	}
	agents, err := o.conn.subagents(ctx, o.id)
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

// tick reports whether the run should end. Once the ceiling passes with work
// still running, it stops the work and pauses the goal, so nothing carries on
// after the run ends, as nothing does after Claude Code's print mode exits.
func (o *oneShotWait) tick(ctx context.Context, now time.Time) bool {
	if o.since.IsZero() {
		return false
	}
	waited := now.Sub(o.since)
	expired := o.ceiling > 0 && waited >= o.ceiling
	if !expired && (!o.notice || waited < oneShotWaitTick) {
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
	o.out.diag(fmt.Sprintf("\nBackground work still running %s after the last turn (%s); stopping it and pausing the goal. Set promptBackgroundWaitMinutes to -1 in code.json to wait indefinitely.\n", formatLimitWait(o.ceiling), work))
	// Paused first: stopping the work releases the check, which would otherwise start a turn nobody follows.
	_, _ = o.conn.goalCommand(ctx, o.id, "pause", "")
	for _, s := range work.shells {
		_ = o.conn.stopShell(ctx, o.id, s.ID)
	}
	for _, a := range work.agents {
		_ = o.conn.subagentStop(ctx, o.id, a.ID)
	}
	return true
}

// announce says what the run waits on, again only when that work changes.
func (o *oneShotWait) announce(work backgroundWork) {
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
		o.out.diag(fmt.Sprintf("\nWaiting for background work to finish (%s). Press Ctrl+C to exit now.\n", work))
	}
}
