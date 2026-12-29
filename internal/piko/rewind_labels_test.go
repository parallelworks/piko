package piko

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func rewindPrompts(a *Agent) []string {
	var prompts []string
	for _, cp := range a.RewindCheckpoints() {
		prompts = append(prompts, cp.Prompt)
	}
	return prompts
}

func checkpointFor(t *testing.T, a *Agent, prompt string) string {
	t.Helper()
	for _, cp := range a.RewindCheckpoints() {
		if cp.Prompt == prompt {
			return cp.ID
		}
	}
	t.Fatalf("no checkpoint for %q in %v", prompt, rewindPrompts(a))
	return ""
}

func TestRewindHandsBackWhatACommandSentOnceItNoLongerResolves(t *testing.T) {
	a := newRewindTestAgent(t)
	run := func() {
		prompt, ok := a.ResolveCustomCommand(t.Context(), "review-pr", "123")
		require.True(t, ok)
		_, err := a.RunTurn(t.Context(), prompt)
		require.NoError(t, err)
	}
	run()
	rewound, err := a.Rewind(t.Context(), checkpointFor(t, a, "/review-pr 123"), serverapi.RewindConversation)
	require.NoError(t, err)
	assert.Equal(t, "/review-pr 123", rewound.Prompt)

	run()
	skills, _, _ := a.skillStateSnapshot()
	a.replaceSkillState(skills, nil, nil, a.workspace)
	rewound, err = a.Rewind(t.Context(), checkpointFor(t, a, "/review-pr 123"), serverapi.RewindConversation)
	require.NoError(t, err)
	assert.Equal(t, "Review pull request 123 line by line.", rewound.Prompt, "a removed command would not run again; what it sent still does")
}

// A scheduled prompt may be the model's own (CronCreate), so it names its turn without counting as the user's words.
func TestScheduledSkillTurnIsLabelledButNotCreditedAsTyped(t *testing.T) {
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sseText("done"))
	}))
	t.Cleanup(model.Close)
	rig := newClientTestRigWithModel(t, model.URL)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/model", PermissionMode: "accept-edits"}, false, false)
	require.NoError(t, err)
	skipModelMetadata(ls.agent)
	suppressAutoName(ls.agent)
	ls.agent.replaceSkillState(map[string]skilldef.Skill{
		"deploy": {Name: "deploy", Description: "deploy safely", UserInvocable: true, Body: "Deploy $ARGUMENTS with care.", Source: skilldef.SourceUser},
	}, nil, nil, ls.agent.workspace)

	require.True(t, ls.enqueueScheduled("job-1", "/deploy prod", false))
	testwait.For(t, "the scheduled turn", func() bool { return len(ls.agent.RewindCheckpoints()) == 1 })
	awaitTurnsSettled(t, ls)

	assert.Equal(t, []string{"/deploy prod"}, rewindPrompts(ls.agent))
	for _, m := range ls.agent.snapshotMessages() {
		assert.Empty(t, skillInvocationMessageText(m), "scheduled text is not marked as what the user typed")
	}
}

// An MCP prompt is fetched when it is submitted, so its command rides with that queued prompt, not a slot the next turn could take.
func TestQueuedMCPPromptKeepsItsCommandAmongOtherQueuedTurns(t *testing.T) {
	external := mcp.NewServer(&mcp.Implementation{Name: "external", Version: "1"}, nil)
	external.AddPrompt(&mcp.Prompt{Name: "review", Arguments: []*mcp.PromptArgument{{Name: "subject", Required: true}}}, func(_ context.Context, request *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "review " + request.Params.Arguments["subject"]}}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return external }, nil)
	externalServer := httptest.NewServer(handler)
	t.Cleanup(externalServer.Close)

	gate := make(chan struct{})
	var requests atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/openai/v1/chat/completions" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		if requests.Add(1) == 1 {
			<-gate
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sseText("done"))
	}))
	t.Cleanup(model.Close)
	rig := newClientTestRigWithModel(t, model.URL)
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	testhome.WriteJSON(t, filepath.Join(home, ".config", "pw", "code.json"), map[string]any{"mcpServers": map[string]any{"catalog": map[string]any{"type": "http", "url": externalServer.URL}}})
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "o:p/model", PermissionMode: "accept-edits"}, false, false)
	require.NoError(t, err)
	skipModelMetadata(ls.agent)
	suppressAutoName(ls.agent)
	testwait.For(t, "the MCP prompt server", func() bool {
		_, ok := ls.agent.findMCPPrompt("mcp__catalog__review")
		return ok
	})

	for _, text := range []string{"plain first", "/mcp__catalog__review auth", "/mcp__catalog__review withdrawn", "plain after"} {
		p, err := ls.resolveUserPrompt(t.Context(), text, false)
		require.NoError(t, err)
		p.turnId = newTurnId()
		_, err = ls.submit(p)
		require.NoError(t, err)
		switch text {
		case "plain first":
			testwait.For(t, "the first turn to reach the model", func() bool { return requests.Load() == 1 })
		case "/mcp__catalog__review withdrawn":
			require.True(t, ls.withdrawQueued(p.turnId), "a withdrawn prompt takes its command with it")
		}
	}
	close(gate)
	testwait.For(t, "all three turns", func() bool { return len(ls.agent.RewindCheckpoints()) == 3 })
	awaitTurnsSettled(t, ls)

	assert.Equal(t, []string{"plain after", "/mcp__catalog__review auth", "plain first"}, rewindPrompts(ls.agent))
	assert.Equal(t, []string{"plain first", "/mcp__catalog__review auth", "plain after"}, userTexts(ls.agent.ConversationHistory()))
	for _, item := range userItems(ls.agent.ConversationHistory()) {
		assert.False(t, item.Untyped, item.Text)
	}
	var mcpMessage parallelworks.ChatMessage
	for _, m := range ls.agent.snapshotMessages() {
		if skillInvocationMessageText(m) == "/mcp__catalog__review auth" {
			mcpMessage = m
		}
	}
	assert.Equal(t, "/mcp__catalog__review auth", userWords(mcpMessage), "the reviewer credits the command, not the server's prompt")

	ls.agent.SetMCPServerEnabled(t.Context(), "catalog", false)
	rewound, err := ls.agent.Rewind(t.Context(), checkpointFor(t, ls.agent, "/mcp__catalog__review auth"), serverapi.RewindConversation)
	require.NoError(t, err)
	assert.Equal(t, "review auth", rewound.Prompt, "a prompt whose server is gone hands back what it sent")
}
