package code

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

const signedOutPrompt = "the feature preview window isn't responsive"

// lapsedSession is a live session on the Claude account lapsed, which is signed out; work is signed in.
func lapsedSession(t *testing.T) (*clientTestRig, *liveSession) {
	t.Helper()
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	for _, name := range []string{"lapsed", "work"} {
		_, err := claudecode.AccountConfig(name, true)
		require.NoError(t, err)
	}
	lapsed, err := appdirs.ConfigPath("claude-code", "accounts", "lapsed")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(lapsed, "signed-out"), nil, 0600))
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default", ClaudeAccount: "lapsed"}, false, false)
	require.NoError(t, err)
	return rig, ls
}

// signedOutSession is a lapsedSession whose first message failed because lapsed is signed out.
func signedOutSession(t *testing.T) (*clientTestRig, *liveSession) {
	t.Helper()
	rig, ls := lapsedSession(t)
	_, err := ls.submit(turnPrompt{text: signedOutPrompt, turnId: newTurnId()})
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	require.Equal(t, claudecode.ErrSignInRequired.Error(), ls.failure())
	require.Len(t, feedEvents(ls, serverapi.EventUserMessage), 1)
	return rig, ls
}

func assistantReplies(ls *liveSession) int {
	replies := 0
	for _, message := range ls.agent.snapshotMessages() {
		if message.Role == "assistant" {
			replies++
		}
	}
	return replies
}

func TestPickingASignedInClaudeAccountSendsTheMessageASignedOutOneFailedOn(t *testing.T) {
	_, ls := signedOutSession(t)
	require.Zero(t, assistantReplies(ls))

	_, err := ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("lapsed")}, false)
	require.ErrorIs(t, err, claudecode.ErrSignInRequired)
	awaitTurnsSettled(t, ls)
	require.Len(t, feedEvents(ls, serverapi.EventUserMessage), 1, "a pick of an account still signed out sent the message")

	_, err = ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("work")}, false)
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	sent := feedEvents(ls, serverapi.EventUserMessage)
	require.Len(t, sent, 2, "picking a signed-in account did not send the message again")
	require.Equal(t, signedOutPrompt, sent[1].Content)
	require.NotEqual(t, sent[0].TurnId, sent[1].TurnId)
	require.Empty(t, ls.failure())
	require.Equal(t, 1, assistantReplies(ls))
	require.Equal(t, "work", ls.agent.ClaudeAccount())
	require.False(t, ls.agent.engine.RemoteTurn())

	_, err = ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("work")}, false)
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	require.Len(t, feedEvents(ls, serverapi.EventUserMessage), 2, "a later pick sent the message a third time")
}

func TestUsingASignedInClaudeAccountSendsTheMessageASignedOutOneFailedOn(t *testing.T) {
	_, ls := signedOutSession(t)
	_, err := ls.agent.HandleSlashCommand(t.Context(), "claude-code", "use work")
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	require.Len(t, feedEvents(ls, serverapi.EventUserMessage), 2)
	require.Equal(t, 1, assistantReplies(ls))
}

func TestARemoteClaudeAccountPickSendsTheMessageAtTheRemoteCeiling(t *testing.T) {
	_, ls := signedOutSession(t)
	_, err := ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("work")}, true)
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	require.Len(t, feedEvents(ls, serverapi.EventUserMessage), 2)
	require.True(t, ls.agent.engine.RemoteTurn(), "a remote pick sent a local message with the local user's grants")
}

func TestAClearedSessionForgetsTheMessageItsSignedOutAccountFailedOn(t *testing.T) {
	rig, ls := signedOutSession(t)
	_, _, err := rig.server.clearSession(t.Context(), ls.currentId(), false, "")
	require.NoError(t, err)
	_, err = ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("work")}, false)
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	require.Len(t, feedEvents(ls, serverapi.EventUserMessage), 1, "the cleared conversation's message was sent into the new one")
}

func TestPickingASignedInClaudeAccountDoesNotRepeatAGoalTurnASignedOutOneFailed(t *testing.T) {
	_, ls := lapsedSession(t)
	ls.mu.Lock()
	gen := ls.goalGen
	ls.mu.Unlock()
	require.True(t, ls.startGoalTurn(gen, "Keep working toward the goal."))
	awaitTurnsSettled(t, ls)
	require.Equal(t, claudecode.ErrSignInRequired.Error(), ls.failure())

	_, err := ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("work")}, false)
	require.NoError(t, err)
	awaitTurnsSettled(t, ls)
	require.Equal(t, claudecode.ErrSignInRequired.Error(), ls.failure(), "the pick ran the goal's directive again")
	require.Zero(t, assistantReplies(ls))
}
