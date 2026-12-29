package piko

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newImagePreviewMCPFixture(t *testing.T, images []serverapi.ImageContent) *mcpFixture {
	t.Helper()
	return newMCPFixture(t, "pictures", mcp.Tool{Name: "render", Description: "Render retained preview evidence"}, "X-Preview-Auth", "fixture-auth", func() *mcp.CallToolResult {
		content := []mcp.Content{&mcp.TextContent{Text: "rendered-preview-evidence"}}
		for _, image := range images {
			content = append(content, &mcp.ImageContent{Data: image.Data, MIMEType: image.Mime})
		}
		return &mcp.CallToolResult{Content: content, StructuredContent: map[string]any{"preview-count": len(images)}}
	})
}

func previewTestImages(t *testing.T) []serverapi.ImageContent {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, 2, 2))
	var encodedPNG bytes.Buffer
	require.NoError(t, png.Encode(&encodedPNG, im))
	im.Set(0, 0, color.RGBA{R: 255, A: 255})
	var encodedJPEG bytes.Buffer
	require.NoError(t, jpeg.Encode(&encodedJPEG, im, nil))
	return []serverapi.ImageContent{{Mime: "image/png", Data: encodedPNG.Bytes()}, {Mime: "image/jpeg", Data: encodedJPEG.Bytes()}}
}

// withOriginalRefs is images as a tool result's previews: each names its
// original by position and says its size, and these fixtures are small enough to be their own previews.
func withOriginalRefs(images []serverapi.ImageContent) []serverapi.ImageContent {
	want := slices.Clone(images)
	for i := range want {
		want[i].Ref = serverapi.OriginalRef(want[i].Data, i)
		want[i].OriginalMime = want[i].Mime
		want[i].OriginalSize = len(want[i].Data)
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(want[i].Data)); err == nil {
			want[i].Width, want[i].Height = cfg.Width, cfg.Height
		}
	}
	return want
}

// assertImagesSentAsNotes checks a request sends no image, only notes on files holding each one's bytes.
func assertImagesSentAsNotes(t *testing.T, body string, images []serverapi.ImageContent) {
	t.Helper()
	sent, notes := requestImages(t, body)
	require.Empty(t, sent, "an earlier turn's image was sent again")
	var saved [][]byte
	for _, path := range notes {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		saved = append(saved, data)
	}
	for _, image := range images {
		assert.Contains(t, saved, image.Data)
	}
}

func historyToolImagePreviews(items []serverapi.HistoryItem) []serverapi.ImageContent {
	var images []serverapi.ImageContent
	for _, item := range items {
		if item.Kind == "tool_result" {
			images = append(images, item.Images...)
		}
	}
	return images
}

func TestWorkflowToolImagePreviewsAndHistorySurviveRestart(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		for _, source := range []string{"file", "mcp"} {
			t.Run(backend+"/"+source, func(t *testing.T) {
				var requests atomic.Int32
				expected := previewTestImages(t)
				var external *mcpFixture
				if source == "file" {
					expected = expected[:1]
				} else {
					external = newImagePreviewMCPFixture(t, expected)
				}
				rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
					assert.Equal(t, backend, request.Backend)
					n := requests.Add(1)
					if n == 1 {
						if source == "mcp" {
							return workflowReply{Tool: "mcp__pictures__render", Arguments: `{}`}
						}
						return workflowReply{Tool: "ReadFile", Arguments: `{"path":"diagram.png"}`}
					}
					if backend == "native" && n > 2 {
						assertImagesSentAsNotes(t, request.Body, expected)
					} else {
						assert.Contains(t, request.Body, "image/png")
						if source == "mcp" {
							assert.Contains(t, request.Body, "image/jpeg")
						}
					}
					if source == "mcp" {
						assert.Contains(t, request.Body, "rendered-preview-evidence")
						assert.Contains(t, request.Body, "preview-count")
					}
					return workflowReply{Text: "retained-tool-image-evidence"}
				}, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
					if external == nil {
						require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "diagram.png"), expected[0].Data, 0o600))
						return
					}
					testhome.WriteJSON(t, filepath.Join(rig.home, ".config", "pw", "code.json"), map[string]any{"mcpServers": map[string]any{
						"pictures": map[string]any{"type": "http", "url": external.url, "headers": map[string]string{"X-Preview-Auth": "fixture-auth"}},
					}})
				})
				want := withOriginalRefs(expected)
				runner := rig.runner(t, ls.id)
				var order []string
				var previews []serverapi.ImageContent
				var imageEvents int
				for message := range runner.RunTurnStreaming(t.Context(), "Read diagram.png and retain its image", nil) {
					if event, ok := message.(wireEvent); ok {
						assert.NotEqual(t, "error", event.GetType(), "%s", event.GetContent())
						order = append(order, event.GetType())
						if event.GetType() == "images" {
							imageEvents++
							previews = append(previews, event.GetImages()...)
						}
					}
				}
				awaitTurnsSettled(t, ls)
				require.EqualValues(t, 2, requests.Load())
				if assert.Len(t, previews, len(expected), "the daemon did not deliver every live tool preview") {
					assert.Equal(t, want, previews)
					assert.Equal(t, 1, imageEvents)
					toolEnd := slices.Index(order, "tool_end")
					require.GreaterOrEqual(t, toolEnd, 0, "the tool never reported its completion")
					assert.Greater(t, slices.Index(order, "images"), toolEnd)
				}
				history, err := runner.SessionHistory(ls.id)
				require.NoError(t, err)
				assert.Equal(t, want, historyToolImagePreviews(history))
				runner.Close()
				ls = restartWorkflowSession(t, rig, ls.id)
				assert.Equal(t, want, historyToolImagePreviews(ls.agent.ConversationHistory()))
				submitWorkflow(t, ls, "Continue from the retained diagram after restart", &requests, 3)
				assert.Equal(t, want, historyToolImagePreviews(ls.agent.ConversationHistory()))
				input, output := ls.agent.UsageTokens()
				require.EqualValues(t, 60, input+output)
				if external != nil {
					require.EqualValues(t, 1, external.calls.Load())
				}
			})
		}
	}
}

func TestWorkflowToolImagesSurviveAccountAndBackendHandoff(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			images := previewTestImages(t)
			external := newImagePreviewMCPFixture(t, images)
			want := withOriginalRefs(images)
			var requests atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				n := requests.Add(1)
				wanted := backend
				if n >= 3 {
					wanted = "claude"
					if n == 4 {
						wanted = "native"
					}
				}
				assert.Equal(t, wanted, request.Backend)
				if n >= 3 && wanted == "claude" {
					assert.True(t, strings.HasSuffix(request.Profile, filepath.Join("accounts", "work")))
				}
				if n == 1 {
					return workflowReply{Tool: "mcp__pictures__render", Arguments: `{}`}
				}
				if wanted == "native" && n > 2 {
					assertImagesSentAsNotes(t, request.Body, images)
				} else {
					assert.Contains(t, request.Body, "image/png")
					assert.Contains(t, request.Body, "image/jpeg")
				}
				assert.Contains(t, request.Body, "rendered-preview-evidence")
				if n >= 3 {
					assert.Contains(t, request.Body, "retained-handoff-image-evidence")
				}
				return workflowReply{Text: "retained-handoff-image-evidence"}
			}, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
				if backend == "native" {
					installNativeClaudeProtocol(t, rig.modelURL)
				}
				_, err := claudecode.CreateAccountConfig(t.Context(), "work")
				require.NoError(t, err)
				testhome.WriteJSON(t, filepath.Join(rig.home, ".config", "pw", "code.json"), map[string]any{"mcpServers": map[string]any{
					"pictures": map[string]any{"type": "http", "url": external.url, "headers": map[string]string{"X-Preview-Auth": "fixture-auth"}},
				}})
			})
			sessionID := ls.id
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Render images for later account and model changes", nil))
			awaitTurnsSettled(t, ls)
			require.Equal(t, want, historyToolImagePreviews(ls.agent.ConversationHistory()))
			require.NoError(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{ClaudeAccount: new("work"), Model: new("claude-code/haiku")}, false))
			submitWorkflow(t, ls, "Continue on the selected Claude account", &requests, 3)
			runtimeBeforeBackend := headerCopy(ls.agent).ClaudeSessionID
			require.NotEmpty(t, runtimeBeforeBackend)
			require.NoError(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("o:p/m")}, false))
			submitWorkflow(t, ls, "Continue on the platform model", &requests, 4)
			require.NoError(t, ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new("claude-code/haiku")}, false))
			submitWorkflow(t, ls, "Continue in a fresh Claude runtime", &requests, 5)
			require.NotEqual(t, runtimeBeforeBackend, headerCopy(ls.agent).ClaudeSessionID)
			require.Equal(t, want, historyToolImagePreviews(ls.agent.ConversationHistory()))
			runner.Close()
			ls = restartWorkflowSession(t, rig, sessionID)
			require.Equal(t, sessionID, ls.id)
			require.Equal(t, "work", ls.agent.ClaudeAccount())
			submitWorkflow(t, ls, "Continue after restarting the daemon", &requests, 6)
			require.Equal(t, want, historyToolImagePreviews(ls.agent.ConversationHistory()))
			require.EqualValues(t, 1, external.calls.Load())
			input, output := ls.agent.UsageTokens()
			require.EqualValues(t, 120, input+output)
		})
	}
}
