package code

import (
	"sync"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

func TestTakeHeldClaudeAccountPreservesTheRemainingSettingsAndClaim(t *testing.T) {
	for _, accountOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "with other settings", true: "account only"}[accountOnly], func(t *testing.T) {
			var mu sync.Mutex
			patch := serverapi.SessionSettingsPatch{ClaudeAccount: new("handoff"), PersistClaudeAccount: true}
			if !accountOnly {
				patch.Model, patch.PersistModel = new("claude-code/opus"), true
				patch.Effort, patch.PersistEffort = new("high"), true
				patch.Allocation, patch.PersistAllocation = new("research"), true
			}
			held := &patch
			account, release := takeHeldClaudeAccount(&mu, &held)
			t.Cleanup(release)
			require.Equal(t, serverapi.SessionSettingsPatch{ClaudeAccount: patch.ClaudeAccount, PersistClaudeAccount: true}, account)
			require.NotNil(t, patch.ClaudeAccount, "taking the account mutated a shared snapshot")
			if accountOnly {
				require.Nil(t, held)
			} else {
				remaining := patch
				remaining.ClaudeAccount, remaining.PersistClaudeAccount = nil, false
				require.Equal(t, &remaining, held)
			}
			empty, noRelease := takeHeldClaudeAccount(&mu, &held)
			noRelease()
			require.Equal(t, serverapi.SessionSettingsPatch{}, empty)
			_, err := claudeAccountUse.reserve("handoff", func() bool { return false })
			require.Error(t, err, "removal could land before the extracted account became current")
			release()
			free, err := claudeAccountUse.reserve("handoff", func() bool { return false })
			require.NoError(t, err)
			free()
		})
	}
}

func TestApplyHeldClaudeAccountConsumesBothHoldsWithoutApplyingModels(t *testing.T) {
	ls := newSettingsTestSession(t)
	a := ls.agent
	model := a.Model()
	_, release := a.beginTurn()
	release = sync.OnceFunc(release)
	defer release()
	startTestTurn(ls)
	defer ls.finishTurn()
	require.True(t, a.holdForTurn(serverapi.SessionSettingsPatch{ClaudeAccount: new("own"), Model: new("o:p/own-next")}))
	require.True(t, ls.holdForTurn(serverapi.SessionSettingsPatch{ClaudeAccount: new("hosted"), Model: new("o:p/hosted-next")}))

	a.applyHeldClaudeAccount()
	require.Equal(t, "hosted", a.ClaudeAccount())
	require.Equal(t, model, a.Model())
	require.Nil(t, a.heldSettings().ClaudeAccount)
	require.Nil(t, ls.heldSettings().ClaudeAccount)
	require.Equal(t, "o:p/own-next", *a.heldSettings().Model)
	require.Equal(t, "o:p/hosted-next", *ls.heldSettings().Model)

	release()
	ls.finishTurn()
	require.Equal(t, "hosted", a.ClaudeAccount(), "the inner hold restored an old account at turn end")
	require.Equal(t, "o:p/hosted-next", a.Model())
}
