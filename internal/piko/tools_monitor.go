package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
)

const (
	monitorBatchWindow    = 200 * time.Millisecond
	defaultMonitorTimeout = 5 * time.Minute
	minMonitorTimeout     = time.Second
	maxMonitorTimeout     = 30 * time.Minute
	maxMonitorLineBytes   = 2 * 1024
	maxMonitorBatchBytes  = 8 * 1024
	monitorLineCutMark    = "…(truncated)"
)

// monitorRate limits a monitor's notifications: burst at once, then one per refill, and a stop once it has been over that for longer than patience.
type monitorRate struct {
	burst    int
	refill   time.Duration
	patience time.Duration
}

var defaultMonitorRate = monitorRate{burst: 10, refill: 2 * time.Second, patience: 30 * time.Second}

type monitorBatch struct {
	lines   []string
	size    int
	dropped int
	// held counts the notifications the rate limit kept back, whose lines these are too.
	held int
}

func (b *monitorBatch) add(line string) {
	b.lines = append(b.lines, line)
	b.size += len(line) + 1
	for b.size > maxMonitorBatchBytes && len(b.lines) > 1 {
		b.size -= len(b.lines[0]) + 1
		b.lines = b.lines[1:]
		b.dropped++
	}
}

func (b *monitorBatch) merge(o monitorBatch) {
	b.dropped += o.dropped
	b.held += o.held
	for _, line := range o.lines {
		b.add(line)
	}
}

func (b *monitorBatch) empty() bool { return len(b.lines) == 0 && b.dropped == 0 }

type monitorThrottle struct {
	rate     monitorRate
	now      func() time.Time
	tokens   int
	refilled time.Time
	// over is when the monitor last went over its rate without coming back under it.
	over time.Time
	held monitorBatch
}

func newMonitorThrottle(rate monitorRate, now func() time.Time) *monitorThrottle {
	return &monitorThrottle{rate: rate, now: now, tokens: rate.burst, refilled: now()}
}

// admit returns b behind whatever was held back, or holds b back too and says how long until the rate allows a notification; an empty b asks only for what is held. flooding reports the monitor has stayed over its rate for longer than the rate's patience.
func (th *monitorThrottle) admit(b monitorBatch) (out monitorBatch, wait time.Duration, flooding bool) {
	if b.empty() && th.held.empty() {
		return monitorBatch{}, 0, false
	}
	now := th.now()
	if n := int(now.Sub(th.refilled) / th.rate.refill); n > 0 {
		th.tokens = min(th.rate.burst, th.tokens+n)
		th.refilled = th.refilled.Add(time.Duration(n) * th.rate.refill)
	}
	if th.tokens == 0 {
		if th.over.IsZero() {
			th.over = now
		}
		if !b.empty() {
			th.held.merge(b)
			th.held.held++
		}
		return monitorBatch{}, th.refilled.Add(th.rate.refill).Sub(now), now.Sub(th.over) > th.rate.patience
	}
	th.tokens--
	// A flood never sends a notification that waited for nothing, so one shows the monitor is back under its rate.
	if th.held.empty() {
		th.over = time.Time{}
	}
	return th.release(b), 0, false
}

// release returns b behind whatever was held back, whatever the rate.
func (th *monitorThrottle) release(b monitorBatch) monitorBatch {
	out := th.held
	th.held = monitorBatch{}
	out.merge(b)
	return out
}

type monitorEvents struct {
	rate    monitorRate
	flushMu sync.Mutex
	// flush takes each batch; last marks the one sent once the script has exited.
	flush func(b monitorBatch, last bool)

	mu      sync.Mutex
	partial []byte
	batch   monitorBatch
	started bool
	timer   *time.Timer
	// retry sends what the rate limit held back once it allows a notification, though the script prints nothing more.
	retry  *time.Timer
	events int
}

func (m *monitorEvents) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.events
}

func (m *monitorEvents) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range p {
		switch {
		case b == '\n':
			m.endLine()
		// One byte past the limit marks a line to cut.
		case len(m.partial) <= maxMonitorLineBytes:
			m.partial = append(m.partial, b)
		}
	}
	m.arm()
	return len(p), nil
}

func (m *monitorEvents) endLine() {
	cut := len(m.partial) > maxMonitorLineBytes
	line := strings.TrimRight(strings.ToValidUTF8(string(textutil.TruncateUTF8(m.partial, maxMonitorLineBytes)), "\uFFFD"), "\r")
	if cut {
		line += monitorLineCutMark
	}
	m.partial = m.partial[:0]
	if strings.TrimSpace(line) != "" {
		m.batch.add(line)
		m.events++
	}
}

func (m *monitorEvents) arm() {
	if m.started && m.timer == nil && !m.batch.empty() {
		m.timer = time.AfterFunc(monitorBatchWindow, m.fire)
	}
}

func (m *monitorEvents) start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.started = true
	m.arm()
}

func (m *monitorEvents) retryIn(wait time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started && m.retry == nil {
		m.retry = time.AfterFunc(wait, func() { m.drain(true, false) })
	}
}

func (m *monitorEvents) fire() { m.drain(false, false) }

// drain flushes the lines batched so far; held flushes with none too, for what the rate limit is holding.
func (m *monitorEvents) drain(held, last bool) {
	m.flushMu.Lock()
	defer m.flushMu.Unlock()
	m.mu.Lock()
	b := m.batch
	m.batch = monitorBatch{}
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	if m.retry != nil {
		m.retry.Stop()
		m.retry = nil
	}
	m.mu.Unlock()
	if held || !b.empty() {
		m.flush(b, last)
	}
}

func (m *monitorEvents) close() {
	m.mu.Lock()
	if len(m.partial) > 0 {
		m.endLine()
	}
	m.started = false
	m.mu.Unlock()
	m.drain(true, true)
}

func (r *shellTaskRegistry) StartMonitor(ctx context.Context, workspace, command, description string, timeout time.Duration, overrides map[string]string, sb *shellSandbox) (*shellTask, error) {
	if r.isClosed() {
		return nil, errShellsClosed
	}
	t := r.newTask(command, description)
	t.timeout = timeout
	throttle := newMonitorThrottle(r.monitorRate, time.Now)
	t.monitor = &monitorEvents{rate: r.monitorRate, flush: func(b monitorBatch, last bool) {
		// A stop is silent: lines sent after it would wake the session the user just quieted.
		if t.stoppedBy() == stoppedByKill {
			return
		}
		if last {
			b = throttle.release(b)
		} else {
			var wait time.Duration
			var flooding bool
			if b, wait, flooding = throttle.admit(b); wait > 0 {
				if flooding {
					r.stop(t, stoppedByFlood)
				} else {
					t.monitor.retryIn(wait)
				}
				return
			}
		}
		if r.onEvents != nil && !b.empty() {
			r.onEvents(t, b)
		}
	}}
	if err := t.launch(ctx, workspace, "bash", overrides, sb, io.MultiWriter(&t.out, t.monitor), &t.out); err != nil {
		return nil, err
	}
	if !r.add(t) {
		t.cancel()
		_ = t.cmd.Wait()
		return nil, errShellsClosed
	}
	t.expiry = time.AfterFunc(timeout, func() { r.stop(t, stoppedByTimeout) })
	t.monitor.start()
	go r.reap(t)
	r.changed()
	return t, nil
}

func (a *Agent) queueMonitorEvents(t *shellTask, b monitorBatch) {
	a.subagentsMu.Lock()
	// Read with the queue held, and queued before it is let go, so an event never lands behind the notice of a stop.
	if t.epoch != a.subagentEpoch || t.stoppedBy() == stoppedByKill {
		a.subagentsMu.Unlock()
		return
	}
	for i := len(a.pendingResults) - 1; i >= 0; i-- {
		p := &a.pendingResults[i]
		if p.id != t.id {
			continue
		}
		if p.monitorBatch != nil && p.monitorEnd == "" {
			p.monitorBatch.merge(b)
			a.subagentsMu.Unlock()
			return
		}
		break
	}
	a.pendingResults = append(a.pendingResults, subagentOutcome{id: t.id, description: t.label(), remote: t.remote, monitorBatch: &b})
	uiSend := a.uiSend
	a.subagentsMu.Unlock()
	if uiSend != nil {
		uiSend(subagentWorkQueuedMsg{})
	}
}

func (a *Agent) queueMonitorEnd(t *shellTask) {
	t.mu.Lock()
	status, exitCode, stopped := t.status, t.exitCode, t.stopped
	t.mu.Unlock()
	end, hint := fmt.Sprintf("exited with code %d", exitCode), fmt.Sprintf("use BashOutput with bash_id %s to read its stderr and full output", t.id)
	switch {
	case stopped == stoppedByTimeout:
		end = fmt.Sprintf("expired after %s with %s delivered", t.timeout, pluralEvents(t.monitor.count()))
		hint = "start it again if you still need the watch, and widen its filter if an expiry with no events was unexpected"
	case stopped == stoppedByFlood:
		end = fmt.Sprintf("stopped after %s of too much output", t.monitor.rate.patience)
		hint = "restart it with a tighter filter that prints only the lines you would act on"
	case status == shellKilled:
		return
	}
	a.queueSubagentOutcome(subagentOutcome{id: t.id, description: t.label(), remote: t.remote, monitorEnd: end, content: hint}, t.epoch)
}

func pluralEvents(n int) string {
	switch n {
	case 0:
		return "no events"
	case 1:
		return "1 event"
	}
	return fmt.Sprintf("%d events", n)
}

func monitorNotice(r subagentOutcome, desc string) string {
	if r.monitorEnd != "" {
		return fmt.Sprintf("[Monitor %s (%s) %s]\n(%s)", r.id, desc, r.monitorEnd, r.content)
	}
	// The script's lines come first, so the line a transcript shows for the event is one of them.
	body := scanSubagentReport(strings.Join(r.monitorBatch.lines, "\n"))
	if r.monitorBatch.dropped > 0 {
		body += fmt.Sprintf("\n(%d earlier lines dropped)", r.monitorBatch.dropped)
	}
	if n := r.monitorBatch.held; n > 0 {
		held := "1 earlier notification was"
		if n > 1 {
			held = fmt.Sprintf("%d earlier notifications were", n)
		}
		body += fmt.Sprintf("\n(output rate too high: %s held back and included here; restart the monitor with a tighter filter if this continues)", held)
	}
	return fmt.Sprintf("[Monitor %s (%s) event]\n%s", r.id, desc, body)
}

type MonitorTool struct {
	bash   *BashTool
	shells *shellTaskRegistry
}

type monitorArgs struct {
	Command                   string `json:"command"`
	Description               string `json:"description"`
	TimeoutMs                 *int   `json:"timeout_ms,omitempty"`
	DangerouslyDisableSandbox *bool  `json:"dangerouslyDisableSandbox,omitempty"`
}

func (t *MonitorTool) Name() string { return "Monitor" }

func (t *MonitorTool) ConfirmPreview(rawArgs json.RawMessage) string {
	args, err := parseArgs[monitorArgs](rawArgs)
	if err != nil {
		return t.Name() + " " + string(rawArgs)
	}
	return args.Command
}

// refuse answers a command Bash's rules or mode forbid, telling PermissionDenied hooks as the registry does for a Bash call.
func (t *MonitorTool) refuse(ctx context.Context, rawArgs json.RawMessage, reason, source string) string {
	t.bash.hooks.DispatchAsync(hooks.PermissionDenied, hooks.PermissionDeniedInput(t.Name(), approval.ToolCallID(ctx), rawArgs, reason, source))
	return "Error: " + reason
}

func (t *MonitorTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Monitor", Arg: "description"}
}

const monitorDescription = `Run a long-lived script in the background and turn every line it writes to stdout into an event. You carry on with other work while events come in as notifications in the conversation. They come whenever the script prints, and none of them is the user speaking, even one that shows up while you wait for the user to answer a question.

Choose by the number of notifications you want:
- Exactly one ("let me know once the server is up / the build is done"): run Bash with run_in_background and a command that ends as soon as the condition holds, such as ` + "`until curl -sf localhost:8080/healthz >/dev/null; do sleep 1; done`" + `. Its exit is your one notification.
- One for each occurrence, until the monitor expires ("tell me whenever an ERROR line shows up"): Monitor with a command that never ends by itself (` + "`tail -f`, `while true`" + `), started again after it expires if you still need it.
- One for each occurrence, up to a known finish ("report every CI check as it completes, and stop once the run is over"): Monitor with a command that prints its lines and then exits.

Events are what the script writes to stdout. Lines printed within 200ms of each other come to you batched as one notification. When the script exits the watch is over, and you get its exit code.

  # One event for every line that matches
  tail -F ./server.log | grep --line-buffered -E "ERROR|FATAL"

  # Print each check on pull request 42 once it has a result, and exit when nothing is pending
  reported=""
  while :; do
    checks=$(gh pr checks 42 --json name,bucket || true)
    finished=$(jq -r 'map(select(.bucket != "pending"))[] | "\(.name): \(.bucket)"' <<<"$checks" | sort)
    comm -13 <(echo "$reported") <(echo "$finished")
    reported=$finished
    jq -e 'length > 0 and all(.[]; .bucket != "pending")' <<<"$checks" >/dev/null && break
    sleep 30
  done

Writing the script:
- Each stage of a pipeline has to flush per line, or events stay buffered and never reach you: use grep --line-buffered, call fflush() in awk, run python with -u. head can't be made to flush, so leave it out.
- Make a poll loop ride out a failure that may pass (` + "`curl ... || true`" + `), so a single bad request does not stop the monitor.
- Poll a remote API every 30s or slower to stay under its rate limits; a local check can run every 0.5-1s.
- Make the description specific, since every event carries it: "failed logins in auth.log", not "log watcher".
- Only stdout makes events. stderr never notifies you, though BashOutput can read it; add 2>&1 to a command you run directly so its errors pass through your filter too.

No event does not mean it worked. When you wait on an outcome, match every way it can end, not just the good one: a filter that looks only for the success line says nothing when the process crashes or hangs. A poll loop over a job's state should print each final state (succeeded, failed, cancelled, timed out). A few extra lines cost less than a failure you never hear about.

A command that runs forever is the wrong fit for one notification: ` + "`tail -f` and `while true`" + ` don't stop by themselves, so once the event you wanted has come, the monitor keeps running until it expires. To learn once that X is ready, run an until loop with Bash and run_in_background. Putting ` + "`grep -m 1`" + ` after ` + "`tail -f`" + ` doesn't help: grep quits on the match, but tail only finds out when it next writes, and if the log has gone quiet it never does, so the pipeline hangs.

Keep output small: each event becomes a message in the conversation, so print only lines you would act on, good or bad, and never a raw log. Notifications are rate-limited. After a burst of 10 you get at most one every 2 seconds, holding the lines printed in between, and a monitor that stays above that rate for 30 seconds is stopped; start it again with a narrower filter. Lines over 2KB are truncated.

Monitor shares Bash's shell environment and its permission checks. A monitor expires after timeout_ms (5 minutes by default, 30 at most); when it does it is stopped and you learn how many events it delivered. If you still need it, start it again; for a watch that lasts (a pull request's checks, following a log), give timeout_ms the maximum and restart it each time it expires. KillShell stops one early.`

func (t *MonitorTool) Description() string {
	return monitorDescription + t.bash.sandboxDescription()
}

func (t *MonitorTool) Parameters() map[string]any {
	props := map[string]any{
		"command": map[string]any{
			"type":        "string",
			"description": "The command or script to run. Every line it prints to stdout is an event, and the watch ends when it exits.",
		},
		"description": map[string]any{
			"type":        "string",
			"description": "A few words naming what this monitor watches for; every event shows them.",
		},
		"timeout_ms": map[string]any{
			"type":        "integer",
			"description": fmt.Sprintf("Milliseconds before the monitor is stopped (default %d, minimum %d; anything above %d is lowered to it). You hear when it expires, and can start it again.", defaultMonitorTimeout.Milliseconds(), minMonitorTimeout.Milliseconds(), maxMonitorTimeout.Milliseconds()),
		},
	}
	t.bash.addLeaveSandboxParameter(props)
	return map[string]any{
		"type": "object", "properties": props,
		"required": []string{"command", "description"},
	}
}

func (args monitorArgs) timeout() time.Duration {
	if args.TimeoutMs == nil {
		return defaultMonitorTimeout
	}
	return time.Duration(min(max(int64(*args.TimeoutMs), minMonitorTimeout.Milliseconds()), maxMonitorTimeout.Milliseconds())) * time.Millisecond
}

func (t *MonitorTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[monitorArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(args.Description) == "" {
		return "", errors.New("description is required")
	}
	asBash := permissions.BashInput(args.Command)
	if reason, ok := t.bash.engine.Denylist().Denies("Bash", asBash); ok {
		return t.refuse(ctx, rawArgs, reason, "rule"), nil
	}
	if d := t.bash.engine.Decide("Bash", asBash); !d.Allow {
		return t.refuse(ctx, rawArgs, d.Reason, "mode"), nil
	}
	call, refused, err := t.bash.authorize(ctx, t.Name(), rawArgs, bashArgs{Command: args.Command, Description: &args.Description, DangerouslyDisableSandbox: args.DangerouslyDisableSandbox})
	if refused != "" || err != nil {
		return refused, err
	}
	timeout := args.timeout()
	task, err := t.shells.StartMonitor(ctx, call.workdir, args.Command, args.Description, timeout, call.overrides, call.sandbox)
	if err != nil {
		//nolint:nilerr
		return "Error: failed to start monitor: " + err.Error(), nil
	}
	next := "Keep working; do not poll or sleep. Events may arrive while you are waiting for the user, and an event is not their reply."
	if task.ofPromptRun {
		next = task.promptRunNote()
	}
	out := fmt.Sprintf("Monitor started · %[1]s · timeout %[2]s\nYou will be notified on each event, and once more when it ends. %[3]s Stop it early with KillShell (shell_id %[1]s).", task.id, timeout, next)
	return call.sandbox.report(out, call.unsandboxed), nil
}
