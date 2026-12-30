package piko

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func newMonitorHarness(t *testing.T, mode permissions.Mode) (*Agent, *MonitorTool, chan *shellTask) {
	t.Helper()
	agent := &Agent{}
	exited := make(chan *shellTask, 1)
	reg := newShellTaskRegistry(agent.currentSubagentEpoch, func(task *shellTask) {
		agent.queueShellExit(task)
		exited <- task
	}, nil)
	reg.onEvents = agent.queueMonitorEvents
	agent.shellTasks = reg
	t.Cleanup(func() { reg.KillAllAndWait(t.Context()) })
	bash := &BashTool{workspace: t.TempDir(), engine: permissions.NewEngine(mode, nil), shells: reg}
	return agent, &MonitorTool{bash: bash, shells: reg}, exited
}

func monitorLines(lines ...string) monitorBatch {
	var b monitorBatch
	for _, line := range lines {
		b.add(line)
	}
	return b
}

func deliveredNotices(agent *Agent) []string {
	agent.deliverPendingSubagentResults()
	var out []string
	for _, m := range agent.Messages() {
		content, _ := m.Content.(string)
		out = append(out, content)
	}
	return out
}

func TestMonitorDeliversStdoutLinesThenHowItEnded(t *testing.T) {
	agent, tool, exited := newMonitorHarness(t, permissions.ModeBypass)
	args, _ := json.Marshal(monitorArgs{Command: "echo one; echo two; echo noise >&2; sleep 0.4; printf three", Description: "watch"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(result, "Monitor started · monitor-1 · timeout 5m0s\n") {
		t.Fatalf("result = %q", result)
	}
	waitShellExit(t, exited)

	got := deliveredNotices(agent)
	want := []string{
		"[Monitor monitor-1 (watch) event]\none\ntwo\nthree",
		"[Monitor monitor-1 (watch) exited with code 0]\n(use BashOutput with bash_id monitor-1 to read its stderr and full output)",
	}
	if strings.Join(got, "\n---\n") != strings.Join(want, "\n---\n") {
		t.Fatalf("notices = %q, want %q", got, want)
	}
	if !isSyntheticUserMessage(got[0]) {
		t.Error("a monitor event is not treated as synthetic")
	}
	if agent.pendingBackgroundAgents() != 0 {
		t.Error("a monitor counted as a background agent")
	}
}

func TestMonitorTimeoutEndsItAndSaysSo(t *testing.T) {
	agent, tool, exited := newMonitorHarness(t, permissions.ModeBypass)
	args, _ := json.Marshal(monitorArgs{Command: "sleep 30", Description: "slow", TimeoutMs: new(100)})
	if result, _ := tool.Execute(t.Context(), args); !strings.Contains(result, "timeout 1s") {
		t.Fatalf("result = %q, want the timeout raised to the 1s minimum", result)
	}
	waitShellExit(t, exited)
	got := deliveredNotices(agent)
	if len(got) != 1 || !strings.HasPrefix(got[0], "[Monitor monitor-1 (slow) expired after 1s with no events delivered]") {
		t.Fatalf("notices = %q", got)
	}
}

func TestMonitorRefusesWhatBashRefuses(t *testing.T) {
	_, tool, _ := newMonitorHarness(t, permissions.ModeReadOnly)
	args, _ := json.Marshal(monitorArgs{Command: "rm -rf build", Description: "clean"})
	result, err := tool.Execute(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(result, "Error: read-only mode allows only non-mutating shell commands") {
		t.Errorf("result = %q, want Bash's refusal", result)
	}
	if n := len(tool.shells.List()); n != 0 {
		t.Errorf("started %d monitors, want none", n)
	}
}

func TestMonitorHonorsBashDenyRules(t *testing.T) {
	for _, mode := range []permissions.Mode{permissions.ModeBypass, permissions.ModeAcceptEdits} {
		_, tool, _ := newMonitorHarness(t, mode)
		tool.bash.engine.SetRules([]permissions.Rule{{Raw: "Bash(touch *)", Kind: permissions.KindDeny}})
		args, _ := json.Marshal(monitorArgs{Command: "touch pwned", Description: "x"})
		result, err := tool.Execute(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(result, "Error: ") || len(tool.shells.List()) != 0 {
			t.Errorf("mode %v: result = %q with %d monitors, want the deny rule's refusal", mode, result, len(tool.shells.List()))
		}
		if _, err := os.Stat(filepath.Join(tool.bash.workspace, "pwned")); err == nil {
			t.Errorf("mode %v: the denied command ran", mode)
		}
	}
}

func TestMonitorThrottleHoldsLinesBackAndSendsThemWithTheNextNotification(t *testing.T) {
	now := time.Unix(0, 0)
	th := newMonitorThrottle(monitorRate{burst: 2, refill: time.Second, patience: 5 * time.Second}, func() time.Time { return now })
	for _, line := range []string{"a", "b"} {
		if out, wait, _ := th.admit(monitorLines(line)); wait != 0 || strings.Join(out.lines, ",") != line {
			t.Fatalf("%s inside the burst: sent %v after a wait of %s", line, out.lines, wait)
		}
	}
	for _, line := range []string{"c", "d"} {
		if _, wait, flooding := th.admit(monitorLines(line)); wait != time.Second || flooding {
			t.Fatalf("%s past the burst: wait %s, flooding %v, want it held back until the refill", line, wait, flooding)
		}
	}
	now = now.Add(time.Second)
	out, wait, _ := th.admit(monitorLines("e"))
	if wait != 0 || strings.Join(out.lines, ",") != "c,d,e" || out.held != 2 {
		t.Fatalf("after a refill: sent %v (held %d) after a wait of %s, want c,d,e with 2 held back", out.lines, out.held, wait)
	}

	// Every notification of a flood carries lines that waited, which is what the patience measures.
	flooded := false
	for i := 0; i < 20 && !flooded; i++ {
		now = now.Add(500 * time.Millisecond)
		_, _, flooded = th.admit(monitorLines("x"))
	}
	if !flooded {
		t.Fatal("a monitor over its rate for longer than the patience was never reported as flooding")
	}
	if left := th.release(monitorLines("last")); left.lines[len(left.lines)-1] != "last" || left.held == 0 {
		t.Errorf("release sent %v (held %d), want the held lines and then last", left.lines, left.held)
	}

	// Going quiet for a while forgives the earlier burst.
	now = now.Add(time.Minute)
	if _, wait, flooding := th.admit(monitorLines("y")); wait != 0 || flooding {
		t.Errorf("after a quiet minute: wait %s, flooding %v", wait, flooding)
	}
}

func TestMonitorThrottleSendsHeldLinesOnTheirOwnAndForgivesAMonitorBackUnderItsRate(t *testing.T) {
	now := time.Unix(0, 0)
	th := newMonitorThrottle(monitorRate{burst: 2, refill: time.Second, patience: 5 * time.Second}, func() time.Time { return now })
	th.admit(monitorLines("a"))
	th.admit(monitorLines("b"))
	if _, wait, _ := th.admit(monitorLines("FATAL")); wait != time.Second {
		t.Fatalf("past the burst: wait %s, want the line held until the refill", wait)
	}

	// Asking for what is held before the refill waits out the rest of it, and counts nothing twice.
	now = now.Add(400 * time.Millisecond)
	if out, wait, _ := th.admit(monitorBatch{}); !out.empty() || wait != 600*time.Millisecond {
		t.Fatalf("before the refill: sent %v after a wait of %s, want 600ms more", out.lines, wait)
	}
	now = now.Add(600 * time.Millisecond)
	out, wait, _ := th.admit(monitorBatch{})
	if wait != 0 || strings.Join(out.lines, ",") != "FATAL" || out.held != 1 {
		t.Fatalf("at the refill: sent %v (held %d) after a wait of %s, want the held line on its own", out.lines, out.held, wait)
	}

	// With nothing held and nothing new there is nothing to send, and no notification is spent on it.
	now = now.Add(time.Second)
	if out, wait, _ := th.admit(monitorBatch{}); !out.empty() || wait != 0 {
		t.Fatalf("nothing held: sent %v after a wait of %s", out.lines, wait)
	}
	if _, wait, _ := th.admit(monitorLines("c")); wait != 0 {
		t.Fatalf("a notification was spent on nothing: c waits %s", wait)
	}

	// At its rate nothing waits, so a later burst starts the patience over.
	for range 6 {
		now = now.Add(time.Second)
		if _, wait, _ := th.admit(monitorLines("tick")); wait != 0 {
			t.Fatalf("a monitor at its rate was held back for %s", wait)
		}
	}
	if _, wait, flooding := th.admit(monitorLines("burst")); wait == 0 || flooding {
		t.Errorf("a burst after 6s at the rate: wait %s, flooding %v, want it held without counting the first burst", wait, flooding)
	}
}

func TestMonitorSendsAHeldLineThoughItsScriptPrintsNothingMore(t *testing.T) {
	agent, tool, _ := newMonitorHarness(t, permissions.ModeBypass)
	tool.shells.monitorRate = monitorRate{burst: 1, refill: time.Second, patience: time.Minute}
	args, _ := json.Marshal(monitorArgs{Command: "echo a; sleep 0.4; echo FATAL boom; sleep 30", Description: "watch"})
	if _, err := tool.Execute(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	testwait.Within(t, 10*time.Second, "the held line to arrive while the script prints nothing more", func() bool {
		return slices.ContainsFunc(deliveredNotices(agent), func(n string) bool { return strings.Contains(n, "FATAL boom") })
	})
	if status, _ := tool.shells.Get("monitor-1").snapshot(); status != shellRunning {
		t.Error("the script had ended, which sends what was held anyway")
	}
}

func TestMonitorStoppedForTooMuchOutputStillDeliversTheLinesThatCausedIt(t *testing.T) {
	agent, tool, exited := newMonitorHarness(t, permissions.ModeBypass)
	tool.shells.monitorRate = monitorRate{burst: 1, refill: time.Hour}
	args, _ := json.Marshal(monitorArgs{Command: "echo first; sleep 0.5; while :; do echo FATAL boom; sleep 0.3; done", Description: "watch"})
	if _, err := tool.Execute(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	waitShellExit(t, exited)

	got := deliveredNotices(agent)
	if len(got) != 2 {
		t.Fatalf("notices = %q, want the events and then the stop", got)
	}
	if !strings.HasPrefix(got[0], "[Monitor monitor-1 (watch) event]\nfirst\nFATAL boom\n") || !strings.Contains(got[0], "held back and included here") {
		t.Errorf("events = %q, want the held-back FATAL line and a note that it was held", got[0])
	}
	if !strings.HasPrefix(got[1], "[Monitor monitor-1 (watch) stopped after 0s of too much output]") {
		t.Errorf("end = %q", got[1])
	}
}

func TestStoppingAMonitorSendsNoEventAfterTheStop(t *testing.T) {
	agent, tool, exited := newMonitorHarness(t, permissions.ModeBypass)
	args, _ := json.Marshal(monitorArgs{Command: "echo one; sleep 0.5; printf unfinished; sleep 30", Description: "watch"})
	if _, err := tool.Execute(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	task := tool.shells.Get("monitor-1")
	testwait.Within(t, 10*time.Second, "the script to print its unfinished line", func() bool {
		tail, _ := task.out.tail(shellTailBytes)
		return strings.Contains(tail, "unfinished") && agent.PendingSubagentWork()
	})
	if got := deliveredNotices(agent); len(got) != 1 || got[0] != "[Monitor monitor-1 (watch) event]\none" {
		t.Fatalf("notices before the stop = %q", got)
	}

	if _, stopped := agent.StopShell("monitor-1"); !stopped {
		t.Fatal("the monitor was not stopped")
	}
	// A flush that read the monitor as running just before the stop queues its lines just after it.
	agent.queueMonitorEvents(task, monitorLines("late"))
	waitShellExit(t, exited)
	if agent.PendingSubagentWork() {
		t.Error("a stopped monitor left work that wakes the session")
	}
	got := deliveredNotices(agent)
	if last := got[len(got)-1]; len(got) != 2 || !strings.HasPrefix(last, "[Background command monitor-1 (watch) was stopped by the user]") {
		t.Errorf("notices = %q, want only the stop after the first event", got)
	}
}

func TestMonitorMarksALineItCutAndKeepsItsLastCharacterWhole(t *testing.T) {
	var got []string
	m := &monitorEvents{flush: func(b monitorBatch, _ bool) { got = append(got, b.lines...) }}
	kept := strings.Repeat("a", maxMonitorLineBytes-1)
	if _, err := m.Write([]byte(kept + "é and the rest of a long line\nshort\n")); err != nil {
		t.Fatal(err)
	}
	m.close()
	if len(got) != 2 || got[0] != kept+monitorLineCutMark || got[1] != "short" {
		t.Fatalf("lines = %q, want the cut line marked and the short one whole", got)
	}
	if !utf8.ValidString(got[0]) || strings.ContainsRune(got[0], utf8.RuneError) {
		t.Errorf("the cut split a character: %q", got[0][len(got[0])-20:])
	}
}

func TestMonitorNoticePutsTheScriptsLinesFirst(t *testing.T) {
	b := monitorBatch{lines: []string{"build: fail"}, dropped: 3, held: 2}
	got := monitorNotice(subagentOutcome{id: "monitor-1", monitorBatch: &b}, "ci")
	want := "[Monitor monitor-1 (ci) event]\nbuild: fail\n(3 earlier lines dropped)\n(output rate too high: 2 earlier notifications were held back and included here; restart the monitor with a tighter filter if this continues)"
	if got != want {
		t.Errorf("notice = %q, want %q", got, want)
	}
}

func TestMonitorConfirmPreviewIsItsCommand(t *testing.T) {
	args, _ := json.Marshal(monitorArgs{Command: "tail -f deploy.log", Description: "deploy errors"})
	if got := (&MonitorTool{}).ConfirmPreview(args); got != "tail -f deploy.log" {
		t.Errorf("preview = %q, want the command alone", got)
	}
}

func TestMonitorRefusalReachesPermissionDeniedHooks(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		mode         permissions.Mode
		rules        []permissions.Rule
	}{
		{name: "a Bash deny rule", source: "rule", mode: permissions.ModeBypass, rules: []permissions.Rule{denyRule("Bash(rm *)")}},
		{name: "read-only mode", source: "mode", mode: permissions.ModeReadOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			denied := filepath.Join(t.TempDir(), "denied.json")
			cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{
				"PermissionDenied": {commandHook(t, "cat > "+denied)},
			}}})
			if len(warns) > 0 {
				t.Fatalf("hook config warnings: %v", warns)
			}
			_, tool, _ := newMonitorHarness(t, tc.mode)
			tool.bash.engine.SetRules(tc.rules)
			engine := hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: tool.bash.workspace})
			tool.bash.hooks = engine

			args, _ := json.Marshal(monitorArgs{Command: "rm -rf build", Description: "clean"})
			result, err := tool.Execute(approval.WithToolCall(t.Context(), "toolu_monitor"), args)
			if err != nil || !strings.HasPrefix(result, "Error: ") {
				t.Fatalf("result = %q, err = %v, want a refusal", result, err)
			}
			engine.Shutdown(10 * time.Second)
			var payload struct {
				ToolName     string `json:"tool_name"`
				ToolUseID    string `json:"tool_use_id"`
				DenialSource string `json:"denial_source"`
			}
			data, err := os.ReadFile(denied)
			if err != nil {
				t.Fatalf("PermissionDenied never fired: %v", err)
			}
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ToolName != "Monitor" || payload.ToolUseID != "toolu_monitor" || payload.DenialSource != tc.source {
				t.Errorf("PermissionDenied = %+v, want Monitor's call with source %s", payload, tc.source)
			}
		})
	}
}

func TestAReviewOfAMonitorRecordsItsCommand(t *testing.T) {
	args, _ := json.Marshal(monitorArgs{Command: "tail -f deploy.log", Description: "deploy errors"})
	if got := approval.ReviewAction("Monitor", args); got != "tail -f deploy.log" {
		t.Errorf("action = %q, want the command the reviewer judged", got)
	}
}

func TestAMonitorWithoutBashGetsTheSessionsHooks(t *testing.T) {
	a := &Agent{tools: NewToolRegistry(ToolRegistryConfig{
		Workspace:  t.TempDir(),
		Engine:     permissions.NewEngine(permissions.ModeBypass, nil),
		OnlyTools:  []string{"Monitor"},
		ShellTasks: newShellTaskRegistry(nil, nil, nil),
	})}
	if a.tools.has("Bash") {
		t.Fatal("Bash was registered, so this tests nothing")
	}
	engine := hooks.NewEngine(t.Context(), hooks.Config{}, hooks.Deps{})
	a.AttachHooks(engine)
	monitor, ok := a.tools.tool("Monitor").(*MonitorTool)
	if !ok {
		t.Fatal("Monitor was not registered")
	}
	if monitor.bash.hooks != engine || monitor.bash.queueNotices == nil {
		t.Error("Monitor's permission hooks are unset when Bash isn't registered")
	}
}

func TestABashDenyRuleRefusesAMonitorAheadOfAHooksAsk(t *testing.T) {
	setTestHome(t)
	cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{
		"PreToolUse": {commandHook(t, `echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask"}}'`)},
	}}})
	if len(warns) > 0 {
		t.Fatalf("hook config warnings: %v", warns)
	}
	agent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, Rules: []permissions.Rule{denyRule("Bash(curl *)")}})
	t.Cleanup(func() { agent.shellTasks.KillAllAndWait(t.Context()) })
	engine := hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: agent.workspace})
	agent.AttachHooks(engine)
	agent.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer {
		t.Error("the hook's ask prompted for a command a deny rule refuses")
		return approval.Answer{Allowed: true}
	}, nil, nil)

	args, _ := json.Marshal(monitorArgs{Command: "curl https://example.com", Description: "fetch"})
	result, err := agent.currentTools().Execute(t.Context(), parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "Monitor", Arguments: string(args)}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Error: Permission to use Bash with command curl https://example.com has been denied."; result.Text != want {
		t.Errorf("result = %q, want %q", result.Text, want)
	}
	engine.Shutdown(10 * time.Second)
}
