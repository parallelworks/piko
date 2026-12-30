package piko

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

const planHeading = "# Plan Mode"

// newPlanningAgent is an agent in plan mode with a few messages; answering runs as its model gets each request.
func newPlanningAgent(t *testing.T, answering func(body string)) *Agent {
	t.Helper()
	setTestHome(t)
	srv := httptest.NewServer(sseHandler(func(body string) (int, string) {
		answering(body)
		return http.StatusOK, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n"
	}))
	t.Cleanup(srv.Close)
	a := NewAgent(AgentConfig{Client: parallelworks.NewClient(srv.URL), Model: "model", Workspace: t.TempDir(), Mode: permissions.ModePlan, SessionId: NewSessionId()})
	t.Cleanup(func() { a.Close(t.Context()) })
	suppressAutoName(a)
	a.SetModelCatalog([]parallelworks.ModelEntry{{ID: "model"}})
	a.rebuildSystemPrompt(t.Context())
	require.True(t, toldToPlan(a))
	for range DefaultPreserveMessages {
		a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "a question"})
		a.appendMessage(parallelworks.ChatMessage{Role: "assistant", Content: "an answer"})
	}
	return a
}

func toldToPlan(a *Agent) bool {
	return strings.Contains(chatcontent.Text(a.snapshotMessages()[0].Content), planHeading)
}

// The summary takes the model a while, and the user can leave plan mode meanwhile.
func TestCompactionKeepsTheSystemPromptOfNow(t *testing.T) {
	var a *Agent
	var bodies []string
	a = newPlanningAgent(t, func(body string) {
		if bodies = append(bodies, body); len(bodies) == 1 {
			a.SetPermissionMode(t.Context(), permissions.ModeAcceptEdits)
		}
	})
	_, compacted, err := a.CompactConversation(t.Context(), "")
	require.NoError(t, err)
	require.True(t, compacted)
	require.Equal(t, estimateMessagesTokens(a.snapshotMessages()), a.usage.LiveContextTokens(), "the context counts another system prompt")
	_, err = a.RunTurn(t.Context(), "go on")
	require.NoError(t, err)
	require.Len(t, bodies, 2)
	require.NotContains(t, bodies[1], planHeading, "the model is still told to plan")
}

// /clear and a rewind put back messages they took earlier, with the system prompt of then.
func TestReplacingTheMessagesKeepsTheSystemPromptOfNow(t *testing.T) {
	a := newPlanningAgent(t, func(string) {})
	taken := a.snapshotMessages()[:1]
	a.SetPermissionMode(t.Context(), permissions.ModeAcceptEdits)
	a.SetMessages(taken, nil)
	require.Len(t, a.snapshotMessages(), 1)
	require.False(t, toldToPlan(a), "the model is still told to plan")
}

// heldUp holds up the first system prompt built with it, which has read the permission mode by the time it asks git about the workspace.
type heldUp struct {
	context.Context
	when           func() bool
	reached, goOn  chan struct{}
	alreadyReached bool
}

func (c *heldUp) Deadline() (time.Time, bool) {
	if !c.alreadyReached && c.when() {
		c.alreadyReached = true
		close(c.reached)
		<-c.goOn
	}
	return c.Context.Deadline()
}

// Building the system prompt runs git, so one begun earlier can be done later.
func TestTheSystemPromptBegunLastStays(t *testing.T) {
	for name, tc := range map[string]struct {
		rebuild func(ctx context.Context, a *Agent)
		// when is how far rebuild has got as the prompt it builds is held up.
		when func(a *Agent, session string) bool
	}{
		"by itself": {
			rebuild: func(ctx context.Context, a *Agent) { a.rebuildSystemPrompt(ctx) },
			when:    func(*Agent, string) bool { return true },
		},
		"as the session is cleared": {
			rebuild: func(ctx context.Context, a *Agent) { _, _ = clearConversation(ctx, a, NewSessionId(), nil) },
			when:    func(a *Agent, session string) bool { return a.sessionId != session },
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newPlanningAgent(t, func(string) {})
			session := a.sessionId
			ctx := &heldUp{Context: t.Context(), when: func() bool { return tc.when(a, session) }, reached: make(chan struct{}), goOn: make(chan struct{})}
			done := make(chan struct{})
			go func() {
				defer close(done)
				tc.rebuild(ctx, a)
			}()
			<-ctx.reached
			a.SetPermissionMode(t.Context(), permissions.ModeAcceptEdits)
			close(ctx.goOn)
			<-done
			require.False(t, toldToPlan(a), "the model is still told to plan")
		})
	}
}

// With -race, this fails when what the user said is rebuilt from messages a new system prompt is written to.
func TestTheSystemPromptCanChangeAsTheMessagesAreReplaced(t *testing.T) {
	a := newPlanningAgent(t, func(string) {})
	taken := a.snapshotMessages()
	replaced := make(chan struct{})
	go func() {
		defer close(replaced)
		a.SetMessages(taken[:3], nil)
	}()
	testwait.For(t, "the messages to be replaced", func() bool { return a.MessageCount() == 3 })
	a.rebuildSystemPrompt(t.Context())
	<-replaced
}

// With -race, this fails when /clear reads the system prompt it keeps from messages a new one is written to.
func TestTheSystemPromptCanChangeAsTheSessionIsCleared(t *testing.T) {
	a := newPlanningAgent(t, func(string) {})
	// Set on the engine, so /clear itself doesn't rebuild the prompt.
	a.engine.SetMode(permissions.ModeAcceptEdits)
	// Holds /clear up once it has read the prompt.
	a.usage.mu.Lock()
	clearing, cleared, rebuilt := make(chan struct{}), make(chan error, 1), make(chan struct{})
	go func() {
		_, err := clearConversation(t.Context(), a, NewSessionId(), func() error {
			close(clearing)
			return nil
		})
		cleared <- err
	}()
	<-clearing
	go func() {
		defer close(rebuilt)
		a.rebuildSystemPrompt(t.Context())
	}()
	testwait.For(t, "the system prompt to change", func() bool { return !toldToPlan(a) })
	a.usage.mu.Unlock()
	require.NoError(t, <-cleared)
	<-rebuilt
	require.False(t, toldToPlan(a), "the model is still told to plan")
}
