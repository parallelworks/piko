package piko

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

const signedOutPrompt = "the feature preview window isn't responsive"

// lapsedSession is a live session on the Claude account lapsed, which is signed out; work is signed in.
func lapsedSession(t *testing.T) (*clientTestRig, *liveSession) {
	t.Helper()
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	for _, name := range []string{"lapsed", "work"} {
		_, err := claudecode.CreateAccountConfig(t.Context(), name)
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

// A message from the host that a remote sign-in sends again is held to what a remote sender may send.
func TestSigningInSendsASkillAgainForWhoeverSignedIn(t *testing.T) {
	for _, tc := range []struct {
		name, text      string
		remote, refused bool
	}{
		{name: "a skill that runs shell, signed in remotely", text: "/deploy", remote: true, refused: true},
		{name: "arguments that run shell, signed in remotely", text: "/notes !`touch ran`", remote: true, refused: true},
		{name: "a skill that runs shell, signed in at the host", text: "/deploy"},
		{name: "a skill that runs none, signed in remotely", text: "/notes for friday", remote: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, ls := lapsedSession(t)
			noSaveErr(t, settings.SaveCodeRemoteMaxPermissionMode("bypass-permissions"))
			ls.agent.SetPermissionModeByName(t.Context(), "bypass-permissions")
			writeSkill(t, filepath.Join(rig.home, ".agents", "skills"), "deploy", "Deploy it. !`touch ran`")
			writeSkill(t, filepath.Join(rig.home, ".agents", "skills"), "notes", "Write the notes.")
			ls.agent.ReloadSkills(t.Context())
			ran := filepath.Join(rig.ws, "ran")
			signIn := func(remote bool) {
				t.Helper()
				_, err := ls.patchSettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("work")}, remote)
				require.NoError(t, err)
				awaitTurnsSettled(t, ls)
			}
			_, err := rig.server.sendMessage(t.Context(), ls.id, serverapi.MessageRequest{Text: tc.text}, false)
			require.NoError(t, err)
			awaitTurnsSettled(t, ls)
			require.Equal(t, claudecode.ErrSignInRequired.Error(), ls.failure())
			if err := os.Remove(ran); err != nil {
				require.ErrorIs(t, err, fs.ErrNotExist)
			}

			signIn(tc.remote)
			require.Equal(t, []string{tc.text, tc.text}, shownMessages(ls))
			ends := turnEnds(ls, feedEvents(ls, serverapi.EventUserMessage)[1].TurnId)
			require.Len(t, ends, 1)
			if !tc.refused {
				require.Equal(t, "done", ends[0].Type, ends[0].Content)
				require.Equal(t, 1, assistantReplies(ls))
				if tc.remote {
					require.NoFileExists(t, ran)
				} else {
					require.FileExists(t, ran)
				}
				return
			}
			_, refusal := ls.resolveUserPrompt(t.Context(), tc.text, true)
			require.ErrorIs(t, refusal, errHostOnly)
			require.Equal(t, "error", ends[0].Type)
			require.Equal(t, refusal.Error(), ends[0].Content)
			require.Zero(t, assistantReplies(ls))
			require.NoFileExists(t, ran)
			require.Empty(t, dropLeadingSystem(ls.agent.snapshotMessages()), "the conversation holds what no model read")
			failed := []string{"user: " + tc.text, "error: " + claudecode.ErrSignInRequired.Error(), "user: " + tc.text, "error: " + refusal.Error()}
			require.Equal(t, failed, windowLines(t, ls))

			signIn(true)
			signIn(false)
			require.Len(t, shownMessages(ls), 2, "signing in again sent the refused message again")

			_, err = rig.server.sendMessage(t.Context(), ls.id, serverapi.MessageRequest{Text: tc.text}, false)
			require.NoError(t, err)
			awaitTurnsSettled(t, ls)
			require.Empty(t, ls.failure())
			require.Equal(t, 1, assistantReplies(ls))
			require.FileExists(t, ran)
			lines := windowLines(t, ls)
			require.Len(t, lines, 6)
			require.Equal(t, append(failed, "user: "+tc.text), lines[:5])
			requireSurvivesRestart(t, rig, ls, lines)
		})
	}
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
