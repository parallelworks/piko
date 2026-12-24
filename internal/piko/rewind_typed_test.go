package piko

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newRewindTestAgent(t *testing.T) *Agent {
	t.Helper()
	setTestHome(t)
	srv := httptest.NewServer(sseHandler(func(string) (int, string) {
		return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n"
	}))
	t.Cleanup(srv.Close)
	a := NewAgent(AgentConfig{
		Client: parallelworks.NewClient(srv.URL), Model: "model", Workspace: t.TempDir(),
		Skills: map[string]skilldef.Skill{
			"deploy": {Name: "deploy", UserInvocable: true, Body: "Deploy $ARGUMENTS with care.", Source: skilldef.SourceUser},
		},
		CustomCommands: map[string]skilldef.Command{
			"review-pr": {Name: "review-pr", Body: "Review pull request $ARGUMENTS line by line.", Source: skilldef.SourceUser},
		},
	})
	suppressAutoName(a)
	t.Cleanup(func() { a.Close(t.Context()) })
	a.SetModelCatalog([]parallelworks.ModelEntry{{ID: "model"}})
	a.sessionId = NewSessionId()
	a.checkpoints = newCheckpointStore(a.sessionId, a.workspace)
	return a
}

func userTexts(items []serverapi.HistoryItem) []string {
	var texts []string
	for _, item := range userItems(items) {
		texts = append(texts, item.Text)
	}
	return texts
}

func TestRewindNamesASlashTurnAsTyped(t *testing.T) {
	a := newRewindTestAgent(t)
	for _, typed := range []struct{ name, args string }{{"review-pr", "123"}, {"deploy", "prod"}} {
		prompt, ok := a.ResolveCustomCommand(t.Context(), typed.name, typed.args)
		if !ok {
			prompt, ok = a.ResolveSkill(t.Context(), typed.name, typed.args)
		}
		require.True(t, ok, typed.name)
		_, err := a.RunTurn(t.Context(), prompt)
		require.NoError(t, err)
	}
	_, err := a.RunTurn(t.Context(), "plain words")
	require.NoError(t, err)

	want := []string{"plain words", "/deploy prod", "/review-pr 123"}
	var prompts []string
	for _, cp := range a.RewindCheckpoints() {
		prompts = append(prompts, cp.Prompt)
	}
	assert.Equal(t, want, prompts)

	assert.Equal(t, []string{"/review-pr 123", "/deploy prod", "plain words"}, userTexts(a.ConversationHistory()))
	var compacted compactionLog
	_, entries, _, _, err := readSessionEntries(a.sessionId, &compacted)
	require.NoError(t, err)
	assert.Equal(t, []string{"/review-pr 123", "/deploy prod", "plain words"}, userTexts(messagesToHistory(entriesToMessages(entries), nil)), "a resumed session shows the commands as typed")

	var command parallelworks.ChatMessage
	for _, m := range a.snapshotMessages() {
		if skillInvocationMessageText(m) == "/review-pr 123" {
			command = m
		}
	}
	assert.Equal(t, "/review-pr 123", userWords(command), "like a skill's, a command's body is instructions, not the user's words, to auto review")

	reply, err := a.Rewind(t.Context(), a.RewindCheckpoints()[2].ID, serverapi.RewindConversation)
	require.NoError(t, err)
	assert.Equal(t, "/review-pr 123", reply.Prompt, "the composer gets back what was typed, which expands again on send")
}

// The composer a rewind hands the command back to may no longer hold the paste its placeholder names.
func TestRewindHandsBackASlashTurnsPasteExpanded(t *testing.T) {
	a := newRewindTestAgent(t)
	placeholder := "[Pasted text #1 +2 lines]"
	prompt, ok := a.ResolveCustomCommand(t.Context(), "review-pr", placeholder)
	require.True(t, ok)
	text, records := expandPastes(prompt, []resolvedPaste{{placeholder: placeholder, id: 1, lines: 2, bytes: 4, inline: true, text: "a\nb\n"}})
	for range a.runTurnStreaming(t.Context(), text, records, nil) {
	}

	assert.Equal(t, []string{"/review-pr " + placeholder}, userTexts(a.ConversationHistory()))
	reply, err := a.Rewind(t.Context(), a.RewindCheckpoints()[0].ID, serverapi.RewindConversation)
	require.NoError(t, err)
	assert.Equal(t, "/review-pr a\nb\n", reply.Prompt)
}

func TestRewindNamesASlashTurnAsTypedOnBothBackends(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			env, _ := promptLifecycleEnv(t, backend, `exit 0`, `{}`)
			env.agent.checkpoints = newCheckpointStore(env.agent.sessionId, env.agent.workspace)
			env.agent.replaceSkillState(nil, map[string]skilldef.Command{
				"review-pr": {Name: "review-pr", Body: "Review pull request $ARGUMENTS line by line.", Source: skilldef.SourceUser},
			}, nil, env.agent.workspace)
			prompt, ok := env.agent.ResolveCustomCommand(t.Context(), "review-pr", "123")
			require.True(t, ok)
			_, err := env.agent.RunTurn(t.Context(), prompt)
			require.NoError(t, err)

			checkpoints := env.agent.RewindCheckpoints()
			require.Len(t, checkpoints, 1)
			assert.Equal(t, "/review-pr 123", checkpoints[0].Prompt)
			assert.Equal(t, []string{"/review-pr 123"}, userTexts(env.agent.ConversationHistory()))
		})
	}
}
