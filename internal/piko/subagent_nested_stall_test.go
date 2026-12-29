package piko

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/turnstop"
	"github.com/stretchr/testify/require"
)

const (
	deployTime  = 10 * time.Minute
	deployCount = 4
)

// deploys is work that outlasts a stall budget while each of its steps stays within it.
var deploys = append(slices.Repeat([]modelStep{deploy}, deployCount), modelStep{text: "deployed them"})

// delegatedDeploys has the main conversation follow script, unasked, with a deploy taking deployTime.
func delegatedDeploys(t *testing.T, script map[string][]modelStep) (ls *liveSession, deployed *atomic.Int32) {
	t.Helper()
	ls, deployed = delegatingSession(t, deployTime, script)
	ls.agent.SetPermissionMode(t.Context(), permissions.ModeBypass)
	ls.agent.SetSubagentDepthLimit(3)
	submitTurn(t, ls, "deploy the builds")
	return ls, deployed
}

// A subagent waiting on a nested one is as live as the nested one is, however deep.
func TestSubagentWaitsForItsNestedOnePastItsStallBudget(t *testing.T) {
	report := modelStep{text: "it is done"}
	for name, tc := range map[string]struct {
		script map[string][]modelStep
		ends   int
	}{
		"at work": {map[string][]modelStep{
			"main": {delegate("middle", false)}, "middle": {delegate("leaf", false), report}, "leaf": deploys,
		}, 2},
		"at work two levels down": {map[string][]modelStep{
			"main": {delegate("top", false)}, "top": {delegate("middle", false), report}, "middle": {delegate("leaf", false), report}, "leaf": deploys,
		}, 3},
		"at work on a follow-up": {map[string][]modelStep{
			"main": {delegate("middle", false)}, "middle": {delegate("leaf", false), followUpOnTask, report}, "leaf": append([]modelStep{{text: "ready"}}, deploys...),
		}, 3},
		// Its result has nowhere else to go, so the subagent asking for it waits after all.
		"at work, asked to run in the background": {map[string][]modelStep{
			"main": {delegate("middle", false)}, "middle": {delegate("leaf", true), report}, "leaf": deploys,
		}, 2},
		"at a usage limit": {map[string][]modelStep{
			"main": {delegate("middle", false)}, "middle": {delegate("leaf", false), report}, "leaf": append([]modelStep{{limited: 2 * defaultSubagentStallTimeout}}, deploys...),
		}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ls, deployed := delegatedDeploys(t, tc.script)
				synctest.Sleep(2*defaultSubagentStallTimeout + deployCount*deployTime + time.Minute)
				awaitTurnsSettled(t, ls)

				require.Empty(t, failedTasks(ls))
				require.Len(t, feedEvents(ls, "subagent_end"), tc.ends)
				require.EqualValues(t, deployCount, deployed.Load())
			})
		})
	}
}

// A follow-up can queue behind a turn the user prompted on the nested subagent, and the subagent asking for it waits for both.
func TestSubagentWaitsForAQueuedNestedTurnPastItsStallBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = time.Minute
		root, nested := stallTestAgents(t, budget, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"report\"}}]}\n\ndata: [DONE]\n\n")
		})
		waiting, _, stop := turnstop.WithStallTimeout(t.Context(), budget)
		defer stop()
		_, endPromptedTurn := nested.beginTurn()
		time.AfterFunc(3*budget, endPromptedTurn)

		content, err := runChildTurn(root, nested, waiting, SubagentRequest{ID: "task-1", Prompt: "go on"}, followUpFromMainMarker, nil)
		require.NoError(t, err)
		require.Equal(t, "report", content)

		synctest.Sleep(budget - time.Second)
		require.NoError(t, waiting.Err(), "cut off before its budget ran out")
		synctest.Sleep(2 * time.Second)
		require.ErrorIs(t, context.Cause(waiting), context.DeadlineExceeded)
	})
}

// A stuck subagent is cut off alone: the ones waiting on it read its failure and go on with work of their own.
func TestSubagentsGoOnAfterANestedOneStalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ls, deployed := delegatedDeploys(t, map[string][]modelStep{
			"main": {delegate("top", false)}, "top": append([]modelStep{delegate("middle", false)}, deploys...),
			"middle": append([]modelStep{delegate("leaf", false)}, deploys...), "leaf": {{hangs: true}},
		})
		synctest.Sleep(defaultSubagentStallTimeout)
		failed := failedTasks(ls)
		require.Len(t, failed, 1)
		require.Contains(t, failed[0], stalledError(defaultSubagentStallTimeout).Error())
		require.Len(t, feedEvents(ls, "subagent_end"), 1)

		synctest.Sleep(2*deployCount*deployTime + time.Minute)
		awaitTurnsSettled(t, ls)
		require.Len(t, failedTasks(ls), 1)
		require.Len(t, feedEvents(ls, "subagent_end"), 3)
		require.EqualValues(t, 2*deployCount, deployed.Load())
	})
}

// A subagent's budget starts over when the nested one it waited on ends, and still runs out if it then hangs.
func TestSubagentThatHangsAfterItsNestedOneIsCutOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ls, _ := delegatedDeploys(t, map[string][]modelStep{
			"main": {delegate("middle", false)}, "middle": {delegate("leaf", false), {hangs: true}}, "leaf": deploys,
		})
		synctest.Sleep(deployCount * deployTime)
		require.Len(t, feedEvents(ls, "subagent_end"), 1)
		synctest.Sleep(defaultSubagentStallTimeout - 2*time.Second)
		require.Len(t, feedEvents(ls, "subagent_end"), 1, "cut off before its budget ran out")

		synctest.Sleep(2 * time.Second)
		awaitTurnsSettled(t, ls)
		failed := failedTasks(ls)
		require.Len(t, failed, 1)
		require.Contains(t, failed[0], stalledError(defaultSubagentStallTimeout).Error())
	})
}

// A nested subagent the user puts back to work is no longer one its stuck parent waits on.
func TestStuckSubagentIsCutOffWhileTheUserPromptsItsNestedOne(t *testing.T) {
	for name, mode := range map[string]permissions.Mode{"at work": permissions.ModeBypass, "waiting for an approval": permissions.ModeAcceptEdits} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ls, deployed := delegatedDeploys(t, map[string][]modelStep{
					"main": {delegate("middle", false)}, "middle": {delegate("leaf", false), {hangs: true}}, "leaf": append([]modelStep{{text: "ready"}}, deploys...),
				})
				ended := feedEvents(ls, "subagent_end")
				require.Len(t, ended, 1)
				ls.agent.SetPermissionMode(t.Context(), mode)
				_, err := ls.submitChildTurn(ended[0].Id, "now deploy them", nil, nil, false)
				require.NoError(t, err)

				synctest.Sleep(defaultSubagentStallTimeout)
				failed := failedTasks(ls)
				require.Len(t, failed, 1)
				require.Contains(t, failed[0], stalledError(defaultSubagentStallTimeout).Error())
				if mode == permissions.ModeAcceptEdits {
					require.Len(t, ls.pendingApprovals(), 1)
					ls.agent.StopSubagent(ended[0].Id)
				} else {
					synctest.Sleep(deployCount * deployTime)
					require.EqualValues(t, deployCount, deployed.Load())
				}
				awaitTurnsSettled(t, ls)
			})
		})
	}
}
