package piko

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/turnstop"
)

func planTool(t *testing.T, mode permissions.Mode, approve PlanApprovalFunc) (*ExitPlanModeTool, *Agent) {
	t.Helper()
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: mode})
	return &ExitPlanModeTool{engine: a.engine, approve: approve, savePlan: a.WritePlanFile}, a
}

func exitPlanArgs(plan string) json.RawMessage {
	raw, _ := json.Marshal(exitPlanModeArgs{Plan: plan})
	return raw
}

// Outside plan mode the call is meaningless, and answering it with a prompt
// would let the model elevate a session the user never put into planning.
func TestExitPlanModeOutsidePlanMode(t *testing.T) {
	tool, _ := planTool(t, permissions.ModeAcceptEdits, func(context.Context, string, string) (PlanDecision, error) {
		t.Fatal("approval prompt shown outside plan mode")
		return PlanDecision{}, nil
	})
	got, err := tool.Execute(t.Context(), exitPlanArgs("# Plan"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(got, "not in plan mode") {
		t.Errorf("result = %q, want a not-in-plan-mode error", got)
	}
}

// A subagent inherits plan mode but gets no approval callback, so it cannot
// approve a plan on the session's behalf.
func TestExitPlanModeWithoutApproval(t *testing.T) {
	tool, _ := planTool(t, permissions.ModePlan, nil)
	got, err := tool.Execute(t.Context(), exitPlanArgs("# Plan"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(got, "approval") {
		t.Errorf("result = %q, want an approval-unavailable error", got)
	}
}

func TestExitPlanModeSubagentHasNoTool(t *testing.T) {
	setTestHome(t)
	approve := func(context.Context, string, string) (PlanDecision, error) {
		return PlanDecision{}, nil
	}
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan})
	root.SetInteractiveCallbacks(nil, nil, approve)
	if root.Tools().tool("ExitPlanMode") == nil {
		t.Fatal("the session root has no ExitPlanMode tool")
	}
	child := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan, SubagentDepth: 1})
	child.SetInteractiveCallbacks(nil, nil, approve)
	if child.Tools().tool("ExitPlanMode") != nil {
		t.Error("a subagent was given the ExitPlanMode tool")
	}
}

// A session with no way to ask — one-shot, --output-format — must not be told
// to call a tool whose only possible answer is that nobody can approve it.
func TestExitPlanModeNeedsAWayToAsk(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModePlan})
	if a.Tools().tool("ExitPlanMode") != nil {
		t.Error("a session that cannot prompt was given the ExitPlanMode tool")
	}
	prompt := buildSystemPrompt(t.Context(), collectInstructionFiles(t.Context(), a.workspace), a.workspace, permissions.ModePlan, a.planPathForPrompt(), a.Tools(), nil, false)
	if !strings.Contains(prompt, "Deliver the plan in your reply") {
		t.Error("the prompt does not tell a session that cannot prompt to answer in its reply")
	}
	if strings.Contains(prompt, "call ExitPlanMode") {
		t.Error("the prompt advertises ExitPlanMode to a session that cannot prompt")
	}
}

// The plan reaches disk before the prompt, so it survives a decision the user
// never makes and a conversation they clear.
func TestExitPlanModeSavesThePlanBeforeAsking(t *testing.T) {
	var pathAtPrompt string
	tool, agent := planTool(t, permissions.ModePlan, func(_ context.Context, _, path string) (PlanDecision, error) {
		pathAtPrompt = path
		body, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("plan file missing when the prompt opened: %v", err)
		}
		if !strings.Contains(string(body), "Do the thing") {
			t.Errorf("plan file holds %q", body)
		}
		return PlanDecision{}, nil
	})
	if _, err := tool.Execute(t.Context(), exitPlanArgs("# Plan\n\nDo the thing.")); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if pathAtPrompt != agent.PlanFilePath() {
		t.Errorf("prompted with %q, want the session plan file %q", pathAtPrompt, agent.PlanFilePath())
	}
}

func TestExitPlanModeInterruptedTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	tool, _ := planTool(t, permissions.ModePlan, func(context.Context, string, string) (PlanDecision, error) {
		cancel()
		return PlanDecision{}, context.Canceled
	})
	got, err := tool.Execute(ctx, exitPlanArgs("# Plan"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(got, "interrupted") {
		t.Errorf("result = %q, want an interruption note", got)
	}
}

// A plan prompt the daemon's stop took down says the daemon stopped it, not the user.
func TestExitPlanModeStoppedByTheDaemon(t *testing.T) {
	ctx, stop := context.WithCancelCause(t.Context())
	tool, _ := planTool(t, permissions.ModePlan, func(context.Context, string, string) (PlanDecision, error) {
		stop(errDaemonStopped)
		return PlanDecision{}, context.Canceled
	})
	got, err := tool.Execute(ctx, exitPlanArgs("# Plan"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.HasPrefix(got, turnstop.Interrupted(string(errDaemonStopped))+" The plan is saved at ") {
		t.Errorf("result = %q, want the daemon's stop and where the plan is", got)
	}
}

func TestPlanDecisionResult(t *testing.T) {
	const path = "/plans/p.md"
	for _, tc := range []struct {
		name     string
		decision PlanDecision
		want     []string
		notWant  []string
	}{
		{name: "approved", decision: PlanDecision{Approved: true, Mode: "accept-edits"}, want: []string{"approved", "accept-edits", path}},
		{name: "cleared", decision: PlanDecision{Approved: true, Mode: "bypass-permissions", Clear: true}, want: []string{"End your turn"}},
		{name: "feedback", decision: PlanDecision{Feedback: "cover the resume path"}, want: []string{"cover the resume path", "ExitPlanMode again"}},
		{name: "approved with a note", decision: PlanDecision{Approved: true, Mode: "bypass-permissions", Feedback: "also cover Modulo"}, want: []string{"approved the plan with one change", "also cover Modulo", "bypass-permissions"}},
		{name: "dismissed", decision: PlanDecision{}, want: []string{"did not approve", path}},
		// A plan the user rewrote by hand has to come back to the model, or it
		// revises the copy it submitted and the next save overwrites the edit.
		{
			name:     "hand-edited",
			decision: PlanDecision{Feedback: "and cover resume", Plan: "# Plan\n\nThe user's own wording."},
			want:     []string{"edited the plan themselves", "The user's own wording"},
		},
		{
			name:     "unedited",
			decision: PlanDecision{Feedback: "and cover resume", Plan: "  # Submitted\n"},
			want:     []string{"and cover resume"},
			notWant:  []string{"edited the plan themselves"},
		},
	} {
		got := planDecisionResult(tc.decision, "# Submitted", path)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s result %q missing %q", tc.name, got, want)
			}
		}
		for _, unwanted := range tc.notWant {
			if strings.Contains(got, unwanted) {
				t.Errorf("%s result %q should not mention %q", tc.name, got, unwanted)
			}
		}
	}
}

// The prompt must not advertise implementing before the user has approved it.
func TestExitPlanModeRejectedKeepsPlanning(t *testing.T) {
	tool, agent := planTool(t, permissions.ModePlan, func(context.Context, string, string) (PlanDecision, error) {
		return PlanDecision{Feedback: "too broad"}, nil
	})
	got, err := tool.Execute(t.Context(), exitPlanArgs("# Plan"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(got, "too broad") {
		t.Errorf("result = %q, want the feedback relayed", got)
	}
	if agent.engine.Mode() != permissions.ModePlan {
		t.Error("a rejected plan left plan mode")
	}
}
