package piko

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/settings"
)

func countedSubagents(a *Agent) int {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	return len(a.subagentStarts)
}

func useSubagentBudget(a *Agent, n int) {
	a.subagentsMu.Lock()
	defer a.subagentsMu.Unlock()
	a.subagentStarts = nil
	for range n {
		a.subagentStarts = append(a.subagentStarts, time.Now())
	}
}

func TestSubagentLimitCountsTheLastDay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &Agent{subagentDailyLimit: 2}
		start := func() error { return a.reserveSubagentSlot(a.currentSubagentEpoch()) }
		require.NoError(t, start())
		time.Sleep(10 * time.Hour) //nolint:forbidigo // synctest's fake clock: part of the day passing is the test
		require.NoError(t, start())
		require.ErrorContains(t, start(), "subagent limit reached (2 in 24 hours), so this one did not start; this session can start another in 14h 0m")

		time.Sleep(14*time.Hour - time.Second) //nolint:forbidigo // synctest's fake clock: stopping just short of a full day is the test
		require.Error(t, start(), "the first start still counts until a full day has passed")
		time.Sleep(time.Second) //nolint:forbidigo // synctest's fake clock: completing the day is the test
		require.NoError(t, start())
		require.ErrorContains(t, start(), "another in 10h 0m")
		require.Equal(t, 2, countedSubagents(a), "a refused start must not count")
	})
}

func TestChangingTheSubagentLimitAppliesToARunningSession(t *testing.T) {
	setTestHome(t)
	synctest.Test(t, func(t *testing.T) {
		a := &Agent{subagentDailyLimit: 1}
		start := func() error { return a.reserveSubagentSlot(a.currentSubagentEpoch()) }
		require.NoError(t, start())
		require.Error(t, start())

		a.SetSubagentDailyLimit(3)
		time.Sleep(time.Hour) //nolint:forbidigo // synctest's fake clock: spaces the starts so each stops counting at its own time
		require.NoError(t, start())
		time.Sleep(time.Hour) //nolint:forbidigo // synctest's fake clock: spaces the starts so each stops counting at its own time
		require.NoError(t, start())
		require.Error(t, start())

		a.SetSubagentDailyLimit(1)
		require.ErrorContains(t, start(), "another in 1d 0h", "with a limit of 1, the newest start has to stop counting first")
	})
}

func TestResumedSessionCountsItsSavedSubagentsFromWhenTheyStarted(t *testing.T) {
	setTestHome(t)
	parent := NewSessionId()
	require.NoError(t, SaveSession(&Session{Id: parent}))
	now := time.Now()
	for task, age := range map[string]time.Duration{
		"task-1": 48 * time.Hour,
		"task-2": 25 * time.Hour,
		"task-3": 2 * time.Hour,
		"task-4": 20 * time.Hour,
	} {
		require.NoError(t, SaveSession(&Session{Id: SubagentSessionId(parent, task), CreatedAt: now.Add(-age), Description: "d"}))
	}
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, SessionId: parent, SubagentDailyLimit: 3})
	a.rehydrateSubagents(t.Context())

	require.NoError(t, a.reserveSubagentSlot(a.currentSubagentEpoch()), "the two subagents older than a day must not count")
	require.ErrorContains(t, a.reserveSubagentSlot(a.currentSubagentEpoch()), "another in 3h 59m", "the oldest subagent still counting started 20 hours ago")
}

func TestSubagentLimitIsAtLeastOne(t *testing.T) {
	setTestHome(t)
	a := &Agent{}
	a.SetSubagentDailyLimit(0)
	require.Equal(t, 1, a.SubagentDailyLimit())
	require.Equal(t, 1, settings.LoadCode().SubagentDailyLimit)
}

func TestWorkspaceSettingsOverrideTheSubagentLimit(t *testing.T) {
	base := settings.CodeSettings{SubagentDailyLimit: 300}
	mergeCodeSettings(&base, &settings.CodeSettings{})
	require.Equal(t, 300, base.SubagentDailyLimit)
	mergeCodeSettings(&base, &settings.CodeSettings{SubagentDailyLimit: 50})
	require.Equal(t, 50, base.SubagentDailyLimit)
}
