package code

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/require"
)

func TestImagePreviewsSurviveHistoryReload(t *testing.T) {
	var data bytes.Buffer
	require.NoError(t, jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 1200, 400)), nil))
	content := multimodalContent("Here is the image", []ImageAttachment{{Data: data.Bytes(), Mime: "image/jpeg"}})
	raw, err := json.Marshal(content)
	require.NoError(t, err)
	var reloaded any
	require.NoError(t, json.Unmarshal(raw, &reloaded))
	for _, content := range []any{content, reloaded} {
		for _, role := range []string{"user", "tool"} {
			history := messagesToHistory([]parallelworks.ChatMessage{{Role: role, Content: content}}, nil)
			require.Len(t, history, 1)
			require.Len(t, history[0].Images, 1)
			preview := history[0].Images[0]
			require.Equal(t, "image/png", preview.Mime)
			require.LessOrEqual(t, len(preview.Data), 256<<10)
			cfg, _, err := image.DecodeConfig(bytes.NewReader(preview.Data))
			require.NoError(t, err)
			require.Equal(t, 640, cfg.Width)
			require.InDelta(t, 3.0, float64(cfg.Width)/float64(cfg.Height), 0.02)
		}
	}
}

func TestContentImagePreviewsRejectInvalidAndRemoteURLs(t *testing.T) {
	for _, url := range []string{"https://example.com/image.png", "file:///tmp/image.png", "data:image/png;base64,broken"} {
		content := []contentPart{{Type: "image_url", ImageURL: &imageURLPart{URL: url}}}
		require.Empty(t, contentImagePreviews(content))
	}
	require.Empty(t, imagePreviews([]ImageAttachment{{Data: []byte("not an image")}}))
}

type imageResultTool struct{ data []byte }

func (t imageResultTool) Name() string               { return "image" }
func (t imageResultTool) Description() string        { return "image" }
func (t imageResultTool) Parameters() map[string]any { return nil }
func (t imageResultTool) Execute(_ context.Context, _ json.RawMessage) (string, error) {
	return "text only", nil
}
func (t imageResultTool) ExecuteContent(_ context.Context, _ json.RawMessage) (string, []serverapi.ImageContent, error) {
	return "image output", []serverapi.ImageContent{{Mime: "image/png", Data: t.data}}, nil
}

func TestExecuteToolPreservesImageContent(t *testing.T) {
	im := image.NewRGBA(image.Rect(0, 0, 2, 2))
	im.Set(0, 0, color.RGBA{R: 255, A: 255})
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, im))
	result, err := executeTool(t.Context(), imageResultTool{data: data.Bytes()}, nil)
	require.NoError(t, err)
	require.Equal(t, "image output", result.Text)
	require.Len(t, result.Images, 1)
	require.Equal(t, data.Bytes(), result.Images[0].Data)
	require.Equal(t, "image/png", result.Images[0].Mime)
}

func TestImageEventCountsTowardReplayBudget(t *testing.T) {
	require.Equal(t, 1024+len("image/png"), eventPayloadBytes(serverapi.StreamEvent{Images: []serverapi.ImageContent{{Mime: "image/png", Data: make([]byte, 1024)}}}))
}

func TestImageResultsStreamAndRemainInHistory(t *testing.T) {
	setTestHome(t)
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 1200, 400))))
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"image-call\",\"function\":{\"name\":\"image\",\"arguments\":\"{}\"}}]}}]}\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient(server.URL), Model: "test"})
	agent.modelMetadataLoaded = true
	agent.tools.AddTools([]ToolImpl{imageResultTool{data: data.Bytes()}})
	var previews []serverapi.ImageContent
	for event := range agent.RunTurnStreaming(t.Context(), "Show the image") {
		if event, ok := event.(AgentStreamEvent); ok {
			require.NotEqual(t, "error", event.Type, event.Content)
			if event.Type == "images" {
				previews = append(previews, event.Images...)
			}
		}
	}
	require.Len(t, previews, 1)
	for _, item := range agent.ConversationHistory() {
		if item.Kind == "tool_result" {
			require.Equal(t, previews, item.Images)
			return
		}
	}
	t.Fatal("image result was missing from history")
}
