package oneshot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/serverapi"
)

func TestWaitTimeoutPausesBeforeStoppingRunningWork(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	ctx := t.Context()
	var calls []string
	var stderr strings.Builder
	wait := NewWait(WaitOptions{
		Minutes:    2,
		Diagnostic: func(s string) { stderr.WriteString(s) },
		FormatDuration: func(d time.Duration) string {
			if d != 2*time.Minute {
				t.Errorf("formatted wait = %s, want 2m", d)
			}
			return "2m"
		},
	}, WaitActions{
		Shells: func(context.Context) ([]serverapi.Shell, error) {
			calls = append(calls, "shells")
			return []serverapi.Shell{{ID: "bash-1", Command: "npm run dev"}}, nil
		},
		Subagents: func(context.Context) ([]serverapi.Subagent, error) {
			calls = append(calls, "subagents")
			return []serverapi.Subagent{
				{ID: "task-1", Description: "already finished", Status: serverapi.SubagentDone},
				{ID: "task-2", Description: "trace requests", Status: serverapi.SubagentRunning},
			}, nil
		},
		PauseGoal: func(context.Context) { calls = append(calls, "pause") },
		StopShell: func(_ context.Context, id string) error {
			calls = append(calls, "stop shell "+id)
			return errors.New("shell already finished")
		},
		StopSubagent: func(_ context.Context, id string) error {
			calls = append(calls, "stop subagent "+id)
			return nil
		},
	})
	if wait.Tick(ctx, now) {
		t.Fatal("wait expired while a turn was running")
	}
	wait.Start(now)
	if wait.Tick(ctx, now.Add(2*time.Minute-time.Second)) || len(calls) != 0 {
		t.Fatalf("checked work before the deadline with notices disabled: %v", calls)
	}
	if !wait.Tick(ctx, now.Add(2*time.Minute)) {
		t.Fatal("background work did not time out at the deadline")
	}
	if want := []string{"shells", "subagents", "pause", "stop shell bash-1", "stop subagent task-2"}; !slices.Equal(calls, want) {
		t.Errorf("calls = %v, want %v", calls, want)
	}
	want := "\nBackground work still running 2m after the last turn (command \"npm run dev\", agent \"trace requests\"); stopping it and pausing the goal. Set promptBackgroundWaitMinutes to -1 in code.json to wait indefinitely.\n"
	if got := stderr.String(); got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestWaitAnnouncesNewWorkAndCanWaitIndefinitely(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var notices []string
	polls := 0
	var shells []serverapi.Shell
	agents := []serverapi.Subagent{{ID: "task-1", Description: "trace requests", Status: serverapi.SubagentRunning}}
	wait := NewWait(WaitOptions{
		Minutes:    -1,
		Notice:     true,
		Diagnostic: func(s string) { notices = append(notices, s) },
	}, WaitActions{
		Shells: func(context.Context) ([]serverapi.Shell, error) {
			polls++
			return shells, nil
		},
		Subagents: func(context.Context) ([]serverapi.Subagent, error) { return agents, nil },
	})
	wait.Start(now)
	if wait.Tick(t.Context(), now.Add(WaitTick-time.Second)) || polls != 0 {
		t.Fatal("checked background work before notice delay")
	}
	for _, elapsed := range []time.Duration{WaitTick, 2 * WaitTick, time.Hour} {
		if wait.Tick(t.Context(), now.Add(elapsed)) {
			t.Fatalf("unlimited wait expired at %s", elapsed)
		}
	}
	wait.Reset()
	if wait.Tick(t.Context(), now.Add(2*time.Hour)) || polls != 3 {
		t.Fatalf("checked work after reset: %d polls, want 3", polls)
	}

	shells = []serverapi.Shell{{ID: "bash-1", Command: strings.Repeat("日", 61)}}
	now = now.Add(2 * time.Hour)
	wait.Start(now)
	if wait.Tick(t.Context(), now.Add(WaitTick)) {
		t.Fatal("unlimited wait expired after a new turn")
	}
	want := []string{
		"\nWaiting for background work to finish (agent \"trace requests\"). Press Ctrl+C to exit now.\n",
		"\nWaiting for background work to finish (command \"" + strings.Repeat("日", 57) + "...\", agent \"trace requests\"). Press Ctrl+C to exit now.\n",
	}
	if !slices.Equal(notices, want) {
		t.Errorf("notices = %q, want %q", notices, want)
	}
}

func TestWaitDoesNotTimeOutOnEmptyOrFailedLookup(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	t.Run("empty", func(t *testing.T) {
		wait := NewWait(WaitOptions{}, WaitActions{
			Shells: func(context.Context) ([]serverapi.Shell, error) { return nil, nil },
			Subagents: func(context.Context) ([]serverapi.Subagent, error) {
				return []serverapi.Subagent{{ID: "task-1", Status: serverapi.SubagentDone}}, nil
			},
		})
		wait.Start(now)
		if wait.Tick(t.Context(), now.Add(defaultWaitCeiling)) {
			t.Fatal("ended at the ceiling without any running work")
		}
	})
	t.Run("failed lookup", func(t *testing.T) {
		wait := NewWait(WaitOptions{}, WaitActions{
			Shells: func(context.Context) ([]serverapi.Shell, error) {
				return []serverapi.Shell{{ID: "shell-1", Command: "go test ./..."}}, nil
			},
			Subagents: func(context.Context) ([]serverapi.Subagent, error) {
				return nil, errors.New("subagents unavailable")
			},
		})
		wait.Start(now)
		if wait.Tick(t.Context(), now.Add(defaultWaitCeiling)) {
			t.Fatal("ended at the ceiling with an incomplete view of background work")
		}
	})
}
