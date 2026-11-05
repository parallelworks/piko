package claudecode

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func nativeProtocolConfig(t *testing.T, modelURL string) Config {
	t.Helper()
	if os.Getenv("PW_TEST_CLAUDE_PROTOCOL") != "1" {
		t.Skip("set PW_TEST_CLAUDE_PROTOCOL=1 to test installed Claude with a synthetic model")
	}
	binary, err := exec.LookPath("claude")
	require.NoError(t, err)
	executable, err := os.Executable()
	require.NoError(t, err)
	var environment []string
	for _, value := range os.Environ() {
		name, _, _ := strings.Cut(value, "=")
		if !strings.HasPrefix(name, "ANTHROPIC_") && !strings.HasPrefix(name, "CLAUDE_") && name != "CLAUDECODE" {
			environment = append(environment, value)
		}
	}
	environment = append(environment, "ANTHROPIC_API_KEY=pw-input-test-not-a-credential", "ANTHROPIC_BASE_URL="+modelURL, "CLAUDE_CONFIG_DIR="+t.TempDir(), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "PW_CLAUDE_LIVE_HOOK=1")
	return Config{Policy: allowClaude, Binary: binary, Env: environment, Workspace: t.TempDir(), Model: "haiku", SessionID: uuid.NewString(), Tools: []string{}, HookCommand: "'" + strings.ReplaceAll(executable, "'", "'\\''") + "' -test.run=TestHookSubprocess", Authorize: func(context.Context, ToolRequest) (Decision, error) {
		t.Error("the input test attempted a tool call")
		return Decision{Behavior: "deny"}, nil
	}}
}

func TestNativeClaudeStructuredInput(t *testing.T) {
	for _, scenario := range []string{"text and image", "image only", "rejected image"} {
		t.Run(scenario, func(t *testing.T) {
			const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aWQAAAABJRU5ErkJggg=="
			var requests atomic.Int32
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					_, _ = io.WriteString(w, `{"input_tokens":10}`)
					return
				}
				requests.Add(1)
				var request struct {
					Messages json.RawMessage `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); !assert.NoError(t, err) {
					return
				}
				assert.Contains(t, string(request.Messages), png)
				assert.Contains(t, string(request.Messages), `"media_type":"image/png"`)
				assert.NotContains(t, string(request.Messages), `"text":""`)
				if scenario == "rejected image" {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"image input rejected"}}`)
					return
				}
				nativeHistoryReply(w, "msg_image")
			}))
			defer model.Close()
			cfg := nativeProtocolConfig(t, model.URL)
			content := []map[string]any{}
			if scenario != "image only" {
				content = append(content, map[string]any{"type": "text", "text": "describe this image"})
			}
			content = append(content, map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": "image/png", "data": png}})
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var errorFrame bool
			var modelOutput bool
			err := runCLI(ctx, cfg, content, func(event Event) error {
				if event.APIFailure() {
					errorFrame = true
				} else if event.Type == "assistant" || event.Type == "stream_event" && event.Event.Type == "content_block_delta" {
					modelOutput = true
				}
				return nil
			})
			if scenario == "rejected image" {
				require.ErrorContains(t, err, "image input rejected")
				require.True(t, errorFrame, "API failure must be distinguishable from accepted model output")
				require.False(t, modelOutput, "rejected input must not appear accepted before the API error")
			} else {
				require.NoError(t, err)
				require.EqualValues(t, 1, requests.Load())
				cfg.Resume = true
				err = runCLI(ctx, cfg, "continue after the image", func(Event) error { return nil })
				require.NoError(t, err)
				require.EqualValues(t, 2, requests.Load())
			}
			require.Positive(t, requests.Load())
		})
	}
}

func TestLiveClaudeImage(t *testing.T) {
	if os.Getenv("PW_TEST_CLAUDE_LIVE") != "1" {
		t.Skip("set PW_TEST_CLAUDE_LIVE=1 to test image understanding with a Claude subscription")
	}
	binary, err := exec.LookPath("claude")
	require.NoError(t, err)
	executable, err := os.Executable()
	require.NoError(t, err)
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, img))
	content := []map[string]any{
		{"type": "text", "text": "Name the dominant color in this image in one lowercase English word. Do not call tools."},
		{"type": "image", "source": map[string]string{"type": "base64", "media_type": "image/png", "data": base64.StdEncoding.EncodeToString(data.Bytes())}},
	}
	cfg := Config{Policy: allowClaude, Binary: binary, Workspace: t.TempDir(), SessionID: uuid.NewString(), Model: "haiku", Tools: []string{}, Env: append(os.Environ(), "PW_CLAUDE_LIVE_HOOK=1"), HookCommand: "'" + strings.ReplaceAll(executable, "'", "'\\''") + "' -test.run=TestHookSubprocess", Authorize: func(context.Context, ToolRequest) (Decision, error) {
		t.Error("vision verification attempted a tool call")
		return Decision{Behavior: "deny"}, nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var reply string
	err = Run(ctx, cfg, content, func(event Event) error {
		if event.Type == "result" {
			reply = event.Result
		}
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, "red", strings.TrimSuffix(strings.TrimSpace(strings.ToLower(reply)), "."))
}

func TestLiveInputReturnsOnceClaudeCodeHasReadTheMessages(t *testing.T) {
	live, stdin := newLiveInput("session", []byte("{\"type\":\"user\"}\n"))
	frames := json.NewDecoder(stdin)
	var frame struct {
		Type      string `json:"type"`
		UUID      string `json:"uuid"`
		RequestID string `json:"request_id"`
	}
	require.NoError(t, frames.Decode(&frame))
	for _, ending := range []string{"answered", "closed"} {
		sent := make(chan error, 1)
		go func() { sent <- live.Send(t.Context(), []UserMessage{{UUID: ending, Content: "direction"}}) }()
		require.NoError(t, frames.Decode(&frame))
		require.Equal(t, "user", frame.Type)
		require.Equal(t, ending, frame.UUID)
		require.NoError(t, frames.Decode(&frame))
		require.Equal(t, "control_request", frame.Type)
		if ending == "answered" {
			live.acknowledge(frame.RequestID)
			require.NoError(t, <-sent)
			require.True(t, live.holding())
			live.take(ending)
			require.False(t, live.holding())
		} else {
			live.close()
			require.ErrorIs(t, <-sent, errInputClosed)
		}
	}
	require.ErrorIs(t, live.Send(t.Context(), nil), errInputClosed)
	unread, _ := newLiveInput("session", nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, unread.Send(ctx, []UserMessage{{UUID: "unread", Content: "direction"}}), context.Canceled)
	require.True(t, unread.holding())
	unread.close()
	require.ErrorIs(t, frames.Decode(&frame), io.EOF)
}
