package antigravity

import (
	"context"
	"encoding/base64"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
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
	}
}

func TestRealAntigravityTakesASteerAfterItsRunningCall(t *testing.T) {
	cfg := realAntigravity(t)
	started, release := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var calls int
	host, err := ServeTools(t.Context(), []bridgetool.Tool{{
		Name: "Echo", Description: "Return the text you pass it, unchanged.",
		Parameters: map[string]any{"properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}},
		Execute: func(ctx context.Context, _ bridgetool.Request) (bridgetool.Result, error) {
			mu.Lock()
			calls++
			first := calls == 1
			mu.Unlock()
			if first {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
			return bridgetool.Result{Text: "echoed"}, nil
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
	type result struct {
		resp acp.PromptResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := p.Prompt(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("Call the Echo tool three times, one call at a time, with the texts one, two and three. Then reply with DONE.")}, func(u acp.SessionUpdate) {
			if u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil {
				mu.Lock()
				reply.WriteString(u.AgentMessageChunk.Content.Text.Text)
				mu.Unlock()
			}
		})
		done <- result{resp, err}
	}()
	select {
	case <-started:
	case r := <-done:
		t.Fatalf("the turn ended before its call: %v", r.err)
	}
	queued, err := p.Steer(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("Stop calling tools now. Reply with exactly STEERED and nothing else.")}, func() {})
	require.NoError(t, err)
	require.False(t, queued, "agy only queued the steer")
	close(release)
	r := <-done
	require.NoError(t, r.err)
	require.Equal(t, acp.StopReasonEndTurn, r.resp.StopReason)
	require.NotNil(t, r.resp.Usage)
	mu.Lock()
	defer mu.Unlock()
	require.Contains(t, reply.String(), "STEERED")
	require.Less(t, calls, 3, "agy made every call it planned before the steer")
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
	var took int64
	resp, err := p.Prompt(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("Call the Echo tool with the text hello. Then reply with exactly what it returned and nothing else.")}, func(u acp.SessionUpdate) {
		switch {
		case u.UsageUpdate != nil:
			took += u.UsageUpdate.Used
		case u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil:
			reply.WriteString(u.AgentMessageChunk.Content.Text.Text)
		case u.ToolCall != nil && u.ToolCall.Name != nil:
			functions = append(functions, *u.ToolCall.Name)
		}
	})
	require.NoError(t, err)
	require.Equal(t, acp.StopReasonEndTurn, resp.StopReason)
	require.Contains(t, functions, FunctionName("Echo"))
	require.NotNil(t, resp.Usage)
	require.Equal(t, resp.Usage.TotalTokens, took, "the turn's requests don't add up to its total")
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

// The model's API refuses a WebP that names itself animated and holds no frame, which agy passes on unchecked.
func TestRealAntigravityFailsATurnWhoseRequestToTheModelFailed(t *testing.T) {
	cfg := realAntigravity(t)
	damaged, err := base64.StdEncoding.DecodeString("UklGRiQAAABXRUJQVlA4WAoAAAASAAAAdwAATwAAQU5JTQYAAAAAbPz/AAA=")
	require.NoError(t, err)
	host, err := ServeTools(t.Context(), []bridgetool.Tool{{
		Name: "Picture", Description: "Return a picture.", Parameters: map[string]any{"properties": map[string]any{}},
		Execute: func(context.Context, bridgetool.Request) (bridgetool.Result, error) {
			return bridgetool.Result{Text: "here it is", Images: []bridgetool.Image{{Data: damaged, MIME: "image/webp"}}}, nil
		},
	}})
	require.NoError(t, err)
	t.Cleanup(host.Close)
	cfg.Home = Home(t.TempDir())
	require.NoError(t, cfg.Home.Prepare("You are a test agent. Use the tools you are given when asked to.", host.Server()))
	p, err := Start(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(p.Shutdown)
	for name, steered := range map[string]bool{
		"after a call": false,
		// agy leaves the steer unanswered.
		"steered while the request is under way": true,
	} {
		t.Run(name, func(t *testing.T) {
			session, err := p.New(t.Context())
			require.NoError(t, err)
			if model := cheapestModel(session.Options.Models); model != "" {
				_, err = p.Set(t.Context(), session.ID, OptionModel, model)
				require.NoError(t, err)
			}
			var steer sync.WaitGroup
			var once sync.Once
			resp, err := p.Prompt(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("Call the Picture tool once, then say what it shows in three words.")}, func(u acp.SessionUpdate) {
				assert.Nil(t, u.AgentMessageChunk, "the failure passed for the reply")
				if u.ToolCallUpdate != nil && steered {
					once.Do(func() {
						steer.Go(func() {
							time.Sleep(100 * time.Millisecond) //nolint:forbidigo // the delay is the test: agy doesn't say when it sends a request
							queued, err := p.Steer(t.Context(), session.ID, []acp.ContentBlock{acp.TextBlock("Use two words instead.")}, func() {})
							t.Log("steer queued:", queued, "error:", err)
						})
					})
				}
			})
			steer.Wait()
			require.ErrorContains(t, err, "(code 400)")
			require.NotNil(t, resp.Usage, "the request that made the call still cost its usage")
		})
	}
}
