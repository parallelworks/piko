package code

import (
	"context"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// planCommand runs /plan and files what it answered. Filed here for the reason
// goalCommand's record is: a client that dies between this reply and its own
// follow-up call would leave the session with a plan and nothing naming it.
func (ls *liveSession) planCommand(ctx context.Context, args, client string) serverapi.PlanResponse {
	resp := ls.agent.planCommand(ctx, args)
	// An `open` answers once the editor exits, so its record is the client's to
	// file; the plan this one showed is filed here and now.
	if resp.Action == serverapi.PlanActionShow {
		ls.recordCommandOutput("plan", args, resp.Plan.Path, client)
	}
	ls.maybeEmitState()
	return resp
}

// approvedRestart is a plan approval with Clear. It carries the plan as the user
// approved it, which the file is not: plan mode lets the model rewrite that file.
type approvedRestart struct {
	plan     string
	mode     string
	planPath string
}

// goRestartFromPlan counts the restart as a pump under the session lock, as
// startTurnLocked does, so a teardown either wins and nothing starts or waits for it.
func (ls *liveSession) goRestartFromPlan(r approvedRestart, remote bool) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.closed {
		return
	}
	ls.pumps.Go(func() { ls.server.restartFromPlan(ls, r, remote) })
}

// restartFromPlan clears the conversation and seeds a fresh turn with the approved plan.
func (s *appServer) restartFromPlan(ls *liveSession, r approvedRestart, remote bool) {
	defer ls.guardSession("the plan restart")
	ctx := s.ctx
	// Cancelled, not waited out: a model that answers ExitPlanMode and keeps
	// calling tools never reaches the clear's quiet window.
	ls.interrupt()
	// The session cancelled the turn itself, so it waits out the whole unwind
	// rather than the quiet window's short grace.
	ls.agent.WaitForTurn()
	// No client named: every window resets from the event, the asker included.
	_, _, err := s.clearLive(ctx, ls, "", func() error {
		// The clear released the plan file, so the reviewed one is adopted back.
		if r.planPath != "" {
			ls.agent.adoptPlanFile(r.planPath)
		}
		path, err := ls.agent.WritePlanFile(r.plan)
		if err != nil {
			return err
		}
		// Raised only once the plan is written, so a failed write leaves plan mode.
		ls.agent.SetPermissionModeByName(ctx, r.mode)
		ls.maybeEmitState()
		prompt := "Implement this approved plan. It is saved at " + path + ", so keep that file current as the work changes it.\n\n" + r.plan
		// The plan rides resolve, not text: text is what every window draws as the
		// user's message, and that is the label, not the whole plan over again.
		ls.queueFirst(turnPrompt{
			text:    "Implement the approved plan (" + path + ")",
			resolve: func(context.Context) string { return prompt },
			turnId:  newTurnId(),
			remote:  remote,
		})
		return nil
	})
	if err != nil {
		ls.emit(serverapi.StreamEvent{Type: "warning", Content: "Could not restart from the plan: " + err.Error()})
	}
}

// queueFirst puts p ahead of anything sent while the fork window was held, which endFork then starts.
func (ls *liveSession) queueFirst(p turnPrompt) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.queued = append([]turnPrompt{p}, ls.queued...)
}
