package code

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/spinner"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

// onBuffers points a -p output at buffers and a clock the test moves.
func onBuffers(t *testing.T, p *oneShotProgress) (stdout, stderr *bytes.Buffer, now *time.Time) {
	t.Helper()
	prevColor := oneShotColor
	oneShotColor = false
	t.Cleanup(func() { oneShotColor = prevColor })
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	clock := time.Unix(1_700_000_000, 0)
	p.stdout, p.stderr = stdout, stderr
	p.now = func() time.Time { return clock }
	p.last = clock
	return stdout, stderr, &clock
}

const eraseLine = "\r" + ansi.EraseEntireLine

// useRegistryToolHeaders heads tool calls as the built-in tools do, for the length of the test.
func useRegistryToolHeaders(t *testing.T) {
	t.Helper()
	reg := NewToolRegistry(ToolRegistryConfig{
		Workspace: t.TempDir(),
		Engine:    permissions.NewEngine(permissions.ModeBypass, nil),
	})
	tui.SetToolHeaders(reg.ToolHeaders())
	t.Cleanup(func() { tui.SetToolHeaders(nil) })
}

// A wait for the model shows a spinner and its length on stderr, and the
// answer that ends the wait erases it before landing, alone, on stdout.
func TestOneShotProgressSpinnerFillsTheWaitAndClearsForTheAnswer(t *testing.T) {
	p := &oneShotProgress{tty: true}
	stdout, stderr, now := onBuffers(t, p)

	*now = now.Add(oneShotIdleDelay / 2)
	p.tick()
	if stderr.Len() != 0 {
		t.Fatalf("the spinner drew before the run went quiet: %q", stderr.String())
	}
	*now = now.Add(2 * time.Second)
	p.tick()
	*now = now.Add(time.Second)
	p.tick()
	want := eraseLine + spinner.Dot.Frames[0] + "Working… (2s)" + eraseLine + spinner.Dot.Frames[1] + "Working… (3s)"
	if got := stderr.String(); got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}

	stderr.Reset()
	p.answer("the answer")
	if got := stdout.String(); got != "the answer" {
		t.Fatalf("stdout = %q, want only the answer", got)
	}
	if got := stderr.String(); got != eraseLine {
		t.Fatalf("the spinner was not erased before the answer: stderr = %q", got)
	}

	// The next wait counts from the answer, not from the start of the run.
	stderr.Reset()
	*now = now.Add(oneShotIdleDelay)
	p.tick()
	if got := stderr.String(); !strings.HasSuffix(got, "Working… (1s)") {
		t.Fatalf("stderr = %q, want the new wait's own length", got)
	}
}

// With stderr redirected, a wait prints a dot per oneShotDotEvery and the next
// line starts on a line of its own.
func TestOneShotProgressDotsWhenStderrIsNotATerminal(t *testing.T) {
	p := &oneShotProgress{}
	stdout, stderr, now := onBuffers(t, p)

	*now = now.Add(oneShotDotEvery - time.Second)
	p.tick()
	if stderr.Len() != 0 {
		t.Fatalf("a dot printed before %s of silence: %q", oneShotDotEvery, stderr.String())
	}
	*now = now.Add(time.Second)
	p.tick()
	p.tick()
	*now = now.Add(oneShotDotEvery)
	p.tick()
	p.progress("● Read(x.go)\n")
	if got := stderr.String(); got != "..\n● Read(x.go)\n" {
		t.Fatalf("stderr = %q", got)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want nothing", stdout)
	}
}

// The answer and stderr sharing a terminal, a spinner drawn after a partial
// line would overwrite it, so it waits for the line to end.
func TestOneShotProgressNeverDrawsOverAPartialAnswerLine(t *testing.T) {
	p := &oneShotProgress{tty: true, shared: true}
	stdout, stderr, now := onBuffers(t, p)

	p.answer("Let me look")
	*now = now.Add(10 * time.Second)
	p.tick()
	if stderr.Len() != 0 {
		t.Fatalf("the spinner drew over the open line: %q", stderr.String())
	}
	p.answer(" around.\n")
	*now = now.Add(2 * time.Second)
	p.tick()
	if !strings.Contains(stderr.String(), "Working… (2s)") {
		t.Fatalf("stderr = %q, want the spinner once the line ended", stderr)
	}
	if got := stdout.String(); got != "Let me look around.\n" {
		t.Fatalf("stdout = %q", got)
	}
}

// --quiet keeps the notices and the answer and drops every progress line and the spinner.
func TestOneShotProgressQuiet(t *testing.T) {
	p := &oneShotProgress{tty: true, quiet: true}
	stdout, stderr, now := onBuffers(t, p)

	stop := p.animate()
	p.progress("● Read(x.go)\n")
	*now = now.Add(10 * time.Second)
	p.tick()
	p.diag("rate limited, retrying\n")
	p.answer("answer")
	stop()
	if got := stderr.String(); got != "rate limited, retrying\n" {
		t.Fatalf("stderr = %q, want the notice alone", got)
	}
	if got := stdout.String(); got != "answer" {
		t.Fatalf("stdout = %q", got)
	}
}

// -p defers the indicator's stop against a panic and also calls it before its last lines,
// so a second stop must do nothing.
func TestOneShotProgressStopsOnlyOnce(t *testing.T) {
	p := &oneShotProgress{tty: true}
	_, stderr, now := onBuffers(t, p)
	*now = now.Add(2 * time.Second)

	stop := p.animate()
	testwait.Within(t, 5*time.Second, "the indicator to draw", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.drawn
	})
	stop()
	erased := stderr.String()
	if !strings.HasSuffix(erased, "Working… (2s)"+eraseLine) {
		t.Fatalf("stderr = %q, want the indicator erased by the stop", erased)
	}
	stop()
	if got := stderr.String(); got != erased {
		t.Fatalf("the second stop wrote %q", strings.TrimPrefix(got, erased))
	}
}

// A subagent's step names its task, and reads like the tool header its call would get in the main turn.
func TestOneShotSubagentStep(t *testing.T) {
	prevColor := oneShotColor
	oneShotColor = false
	t.Cleanup(func() { oneShotColor = prevColor })
	useRegistryToolHeaders(t)

	name := oneShotSubagentName(serverapi.StreamEvent{Type: "subagent_start", Name: "find\nconfig", AgentType: "scout"})
	if name != "find config" {
		t.Errorf("name = %q, want the task's description on one line", name)
	}
	if got := oneShotSubagentName(serverapi.StreamEvent{Type: "subagent_start", AgentType: "scout"}); got != "scout" {
		t.Errorf("undescribed task = %q, want its agent type", got)
	}
	if got := oneShotSubagentStep(name, serverapi.StreamEvent{Type: "subagent_action", Content: "ReadFile", Args: `{"path":"config.go"}`}); got != "  find config → Read(config.go)" {
		t.Errorf("tool step = %q", got)
	}
	if got := oneShotSubagentStep(name, serverapi.StreamEvent{Type: "subagent_action", Content: "received direction"}); got != "  find config → received direction" {
		t.Errorf("text step = %q", got)
	}

	// The daemon sends no tool_start for a Task call, so the run's start heads it as the call would.
	if got := oneShotSubagentHeader(serverapi.StreamEvent{Type: "subagent_start", Name: "find config", AgentType: "scout"}); got != "● scout(find config)" {
		t.Errorf("header = %q", got)
	}
	if got := oneShotSubagentHeader(serverapi.StreamEvent{Type: "subagent_start", Args: "look for the config loader"}); got != "● Task(look for the config loader)" {
		t.Errorf("undescribed header = %q", got)
	}
	if got := oneShotSubagentEnd(name, serverapi.StreamEvent{Type: "subagent_end", Result: "2 tool uses · 1.2k tokens"}); got != "  ⎿ find config: 2 tool uses · 1.2k tokens" {
		t.Errorf("end = %q", got)
	}
	if got := oneShotSubagentEnd(name, serverapi.StreamEvent{Type: "subagent_end", Result: "timed out · 0 tool uses", IsError: true}); got != "  ⎿ find config failed: timed out · 0 tool uses" {
		t.Errorf("failed end = %q", got)
	}
	if got := oneShotSubagentEnd(name, serverapi.StreamEvent{Type: "subagent_end", IsError: true, Interrupted: true}); got != "  ⎿ find config: interrupted" {
		t.Errorf("stopped end = %q", got)
	}
}
