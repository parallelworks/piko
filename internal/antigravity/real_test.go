package antigravity

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/parallelworks/piko/internal/bridgetool"
)

// realAntigravity skips unless the developer asks to run the installed, signed-in agy, which spends a little of the account's quota.
func realAntigravity(t *testing.T) Config {
	t.Helper()
	if os.Getenv("PW_TEST_ANTIGRAVITY") != "1" {
		t.Skip("set PW_TEST_ANTIGRAVITY=1 to test the installed, signed-in Antigravity CLI")
	}
	return Config{Version: "test"}
}

func cheapestModel(models []Choice) string {
	for _, model := range models {
		if strings.Contains(model.Value, "hydrogen") {
			return model.Value
		}
	}
	return ""
}

func TestRealAntigravityDiscoversModels(t *testing.T) {
	cfg := realAntigravity(t)
	models, account, err := Discover(t.Context(), t.TempDir(), cfg)
	require.NoError(t, err)
	require.NotEmpty(t, models)
	require.NotEmpty(t, account.Version)
	for _, model := range models {
		require.NotEmpty(t, model.ID)
		require.NotEmpty(t, model.Name)
		if model.DefaultEffort != "" {
			require.Contains(t, model.Efforts, model.DefaultEffort)
		}
	}
}

func TestRealAntigravityRunsPikoTools(t *testing.T) {
	cfg := realAntigravity(t)
	var mu sync.Mutex
	var calls []string
	host, err := ServeTools(t.Context(), []bridgetool.Tool{{
		Name: "Echo", Description: "Return the text you pass it, unchanged.",
		Parameters: map[string]any{"properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}},
		Execute: func(_ context.Context, request bridgetool.Request) (bridgetool.Result, error) {
			mu.Lock()
			calls = append(calls, string(request.Input))
			mu.Unlock()
			return bridgetool.Result{Text: "echo: zebra-42"}, nil
		},
	}})
	require.NoError(t, err)
	t.Cleanup(host.Close)
	cfg.Home = Home(t.TempDir())
	require.NoError(t, cfg.Home.Prepare("You are a test agent. Use the tools you are given when asked to.", host.Server()))
	p, err := Start(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(p.Shutdown)
	session, err := p.New(t.Context())
	require.NoError(t, err)
	if model := cheapestModel(session.Options.Models); model != "" {
		_, err = p.Set(t.Context(), session.ID, OptionModel, model)
		require.NoError(t, err)
	}
	var reply strings.Builder
	var functions []string
	resp, err := p.Prompt(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("Call the Echo tool with the text hello. Then reply with exactly what it returned and nothing else.")}, func(u acp.SessionUpdate) {
		switch {
		case u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil:
			reply.WriteString(u.AgentMessageChunk.Content.Text.Text)
		case u.ToolCall != nil && u.ToolCall.Name != nil:
			functions = append(functions, *u.ToolCall.Name)
		}
	})
	require.NoError(t, err)
	require.Equal(t, acp.StopReasonEndTurn, resp.StopReason)
	require.Contains(t, functions, FunctionName("Echo"))
	name, ok := host.Tool(FunctionName("Echo"))
	require.True(t, ok)
	require.Equal(t, "Echo", name)
	mu.Lock()
	require.Len(t, calls, 1)
	mu.Unlock()
	require.Contains(t, reply.String(), "zebra-42")

	checkpoint, err := p.Fork(t.Context(), session.ID)
	require.NoError(t, err)
	require.NotEqual(t, session.ID, checkpoint.ID)
	require.NoError(t, p.Close(t.Context(), checkpoint.ID))
	require.NoError(t, cfg.Home.Forget(checkpoint.ID))
	p.Shutdown()

	p, err = Start(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(p.Shutdown)
	_, err = p.Resume(t.Context(), session.ID)
	require.NoError(t, err)
	_, err = p.Resume(t.Context(), checkpoint.ID)
	require.Error(t, err, "a forgotten conversation can't be resumed")
}
