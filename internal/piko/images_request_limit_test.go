package piko

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// noisyPNG barely compresses, so like a busy screenshot its size follows its pixel count.
func noisyPNG(t *testing.T, seed uint64, side int) []byte {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 2))
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	for i := range img.Pix {
		img.Pix[i] = byte(rng.Uint32())
		if i%4 == 3 {
			img.Pix[i] = 0xff
		}
	}
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, img))
	return data.Bytes()
}

func pngAttachments(shots ...[]byte) []modelimage.Attachment {
	images := make([]modelimage.Attachment, len(shots))
	for i, shot := range shots {
		images[i] = modelimage.Attachment{Placeholder: fmt.Sprintf("[Image #%d]", i+1), Mime: "image/png", Data: shot}
	}
	return images
}

func chatBody(t *testing.T, messages []parallelworks.ChatMessage) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"messages": messages})
	require.NoError(t, err)
	return string(raw)
}

func requestBytes(messages []parallelworks.ChatMessage) int64 {
	return jsonBytes([]any{messages, []parallelworks.Tool(nil)})
}

// tooLargeBody is how a gateway relays an upstream AI gateway's rejection of a request over limit bytes; a current gateway adds the code.
func tooLargeBody(limit int, code string) string {
	return fmt.Sprintf(`{"error":{"message":"Request body is too large. Maximum size is %d bytes.","type":"error","code":%q}}`, limit, code)
}

// Images pasted with the prompt are what the model is asked about, so they shrink rather than go.
func TestImagesTheModelHasNotSeenShrinkToFit(t *testing.T) {
	agent, _ := imageTurnAgent(t)
	shots := [][]byte{noisyPNG(t, 1, 300), noisyPNG(t, 2, 300), noisyPNG(t, 3, 300)}
	messages := []parallelworks.ChatMessage{{Role: "user", Content: multimodalContent("compare these", pngAttachments(shots...))}}
	limit := requestBytes(messages) / 2

	fitted := agent.withinRequestLimit(messages, nil, limit, map[string]string{})

	require.LessOrEqual(t, requestBytes(fitted), limit)
	sent, notes := requestImages(t, chatBody(t, fitted))
	require.Empty(t, notes)
	require.Len(t, sent, len(shots))
	for i := range sent {
		require.Less(t, len(sent[i]), len(shots[i]))
		_, err := png.DecodeConfig(bytes.NewReader(sent[i]))
		require.NoError(t, err, "image %d", i)
	}
}

// A path the model can read the image from is worth more than an image shrunk past reading, or one that can't be shrunk.
func TestImagesThatCannotBeShrunkUsefullyAreNoted(t *testing.T) {
	shots := []modelimage.Attachment{{Mime: "image/png", Data: noisyPNG(t, 1, 300)}, {Mime: "image/png", Data: noisyPNG(t, 2, 300)}}
	undecodable := []modelimage.Attachment{{Mime: "image/png", Data: make([]byte, 300<<10)}}
	tests := []struct {
		name   string
		images []modelimage.Attachment
		limit  func(request int64) int64
	}{
		{"too small to read", shots, func(int64) int64 { return 2 * minShrunkImageBytes }},
		{"can't be decoded", undecodable, func(request int64) int64 { return request / 2 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent, _ := imageTurnAgent(t)
			messages := []parallelworks.ChatMessage{{Role: "user", Content: multimodalContent("look", tt.images)}}

			fitted := agent.withinRequestLimit(messages, nil, tt.limit(requestBytes(messages)), map[string]string{})

			sent, notes := requestImages(t, chatBody(t, fitted))
			require.Empty(t, sent)
			require.Len(t, notes, len(tt.images))
		})
	}
}

// Every request of a turn shrinks the same images, so one shrunk earlier is reused while it still fits.
func TestAShrunkImageIsReusedWhileItFits(t *testing.T) {
	agent, _ := imageTurnAgent(t)
	shot, tiny := noisyPNG(t, 1, 300), encodedPNG(t, 4, 4)
	url := imagePart("image/png", shot).ImageURL.URL
	request := func() []parallelworks.ChatMessage {
		return []parallelworks.ChatMessage{{Role: "user", Content: multimodalContent("look", pngAttachments(shot))}}
	}
	limit := requestBytes(request()) / 2

	shrunk := map[string]string{url: imagePart("image/png", tiny).ImageURL.URL}
	sent, _ := requestImages(t, chatBody(t, agent.withinRequestLimit(request(), nil, limit, shrunk)))
	require.Equal(t, [][]byte{tiny}, sent)

	shrunk[url] = url
	sent, _ = requestImages(t, chatBody(t, agent.withinRequestLimit(request(), nil, limit, shrunk)))
	require.Len(t, sent, 1)
	require.Less(t, len(sent[0]), len(shot))
	require.NotEqual(t, url, shrunk[url], "an image that no longer fits is shrunk again and kept in its place")
}

func TestRequestTooLargeReadsEveryShape(t *testing.T) {
	const upstreamTooLarge = "Request body is too large. Maximum size is 10485760 bytes."
	tests := []struct {
		name      string
		err       error
		wantLimit int64
		want      bool
	}{
		{"gateway 413 with the provider's limit", &parallelworks.APIError{StatusCode: http.StatusRequestEntityTooLarge, Body: []byte(tooLargeBody(10485760, "ai_request_too_large"))}, 10485760, true},
		{"a 400 that says too large", &parallelworks.APIError{StatusCode: http.StatusBadRequest, Body: []byte(`{"error":{"message":"` + upstreamTooLarge + `","type":"error"}}`)}, 10485760, true},
		{"code on a stream error", &parallelworks.SSEStreamError{Code: "ai_request_too_large", Message: "The request is larger than the AI provider accepts"}, 0, true},
		{"a size and a limit", errors.New("request of 12000000 bytes exceeds the limit of 10485760 bytes: payload too large"), 10485760, true},
		{"anthropic names no limit", &parallelworks.APIError{StatusCode: http.StatusBadRequest, Body: []byte(`{"type":"error","error":{"type":"request_too_large","message":"Request exceeds the maximum size"}}`)}, 0, true},
		{"a bare 413", &parallelworks.APIError{StatusCode: http.StatusRequestEntityTooLarge}, 0, true},
		{"another rejection", &parallelworks.APIError{StatusCode: http.StatusBadRequest, Body: []byte(`{"error":{"message":"model does not exist"}}`)}, 0, false},
		{"a context overflow", errors.New("prompt is too long: 250000 tokens > 200000 maximum"), 0, false},
		{"no error", nil, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			limit, ok := requestTooLarge(tt.err)
			require.Equal(t, tt.want, ok)
			require.Equal(t, tt.wantLimit, limit)
		})
	}
}

func TestARequestRejectedForItsBytesLeavesTheContextWindow(t *testing.T) {
	agent, _ := recordingAgent(t, t.TempDir(), func(string) (int, string) {
		return http.StatusRequestEntityTooLarge, tooLargeBody(1<<20, "ai_request_too_large")
	})

	_, _ = agent.RunTurn(t.Context(), strings.Repeat("context ", int(minLearnableWindow)))

	require.NotContains(t, agent.learnedWindows, agent.Model())
}

// A message that names only the request's own size bounds it as one that names nothing.
func TestANamedSizeAtOrAboveTheRejectedOneIsNoLimit(t *testing.T) {
	agent, _ := imageTurnAgent(t)
	const rejected = 12 << 20

	agent.noteRequestTooLarge("named", rejected, rejected+1024)
	agent.noteRequestTooLarge("unnamed", rejected, 0)

	require.Equal(t, agent.requestByteLimit("unnamed"), agent.requestByteLimit("named"))
}

// The provider names its limit once; every later request of the session fits it from the start.
func TestPastedImagesOverTheProvidersLimitAreResentSmaller(t *testing.T) {
	const limit = 1 << 20
	tests := []struct {
		name   string
		status int
		code   string
	}{
		{"current gateway", http.StatusRequestEntityTooLarge, "ai_request_too_large"},
		{"gateway without the code", http.StatusRequestEntityTooLarge, ""},
		{"a 400 that says too large", http.StatusBadRequest, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent, requests := recordingAgent(t, t.TempDir(), func(body string) (int, string) {
				if len(body) > limit {
					return tt.status, tooLargeBody(limit, tt.code)
				}
				return http.StatusOK, seenReply
			})
			shots := [][]byte{noisyPNG(t, 1, 300), noisyPNG(t, 2, 300), noisyPNG(t, 3, 300)}

			_, err := agent.RunTurn(t.Context(), "compare [Image #1] [Image #2] [Image #3]", pngAttachments(shots...)...)
			require.NoError(t, err)
			require.Len(t, *requests, 2)
			require.Greater(t, len((*requests)[0]), limit)
			require.LessOrEqual(t, len((*requests)[1]), limit)
			sent, notes := requestImages(t, (*requests)[1])
			require.Len(t, sent, len(shots), "the prompt's images shrink rather than go")
			require.Empty(t, notes)
			require.Contains(t, (*requests)[1], `"tools"`, "a too-large request is not retried in chat-only mode")

			more := [][]byte{noisyPNG(t, 4, 300), noisyPNG(t, 5, 300), noisyPNG(t, 6, 300)}
			_, err = agent.RunTurn(t.Context(), "and [Image #1] [Image #2] [Image #3]", pngAttachments(more...)...)
			require.NoError(t, err)
			require.Len(t, *requests, 3)
			require.LessOrEqual(t, len((*requests)[2]), limit)
			sent, notes = requestImages(t, (*requests)[2])
			require.Len(t, sent, len(more))
			require.Len(t, notes, len(shots))
		})
	}
}

// A provider's limit is the same for every agent of a session, so one subagent's rejection fits the others' first requests.
func TestASubagentsRejectionFitsTheSessionsOtherAgents(t *testing.T) {
	const limit = 1 << 20
	rejected := 0
	root, requests := recordingAgent(t, t.TempDir(), func(body string) (int, string) {
		if len(body) > limit {
			rejected++
			return http.StatusRequestEntityTooLarge, tooLargeBody(limit, "ai_request_too_large")
		}
		return http.StatusOK, seenReply
	})
	child := func(id string) *Agent {
		c := root.newChildAgent(root, childSpec{taskId: id, model: root.Model(), workspace: root.workspace, mode: permissions.ModeReadOnly})
		t.Cleanup(func() { c.Close(t.Context()) })
		return c
	}
	shots := func(seed uint64) []modelimage.Attachment {
		return pngAttachments(noisyPNG(t, seed, 300), noisyPNG(t, seed+1, 300), noisyPNG(t, seed+2, 300))
	}

	_, err := child("task-1").RunTurn(t.Context(), "compare [Image #1] [Image #2] [Image #3]", shots(1)...)
	require.NoError(t, err)
	require.Equal(t, 1, rejected)

	_, err = child("task-2").RunTurn(t.Context(), "compare [Image #1] [Image #2] [Image #3]", shots(4)...)
	require.NoError(t, err)
	_, err = root.RunTurn(t.Context(), "compare [Image #1] [Image #2] [Image #3]", shots(7)...)
	require.NoError(t, err)
	require.Equal(t, 1, rejected, "a sibling or the root sent a request the first rejection already showed was too large")
	for _, request := range (*requests)[1:] {
		require.LessOrEqual(t, len(request), limit)
	}
}

// Screenshots the model reads one by one stay in the turn's requests until one is rejected, and the resend drops the first read.
func TestReadingScreenshotsPastTheProvidersLimitResendsWithoutTheFirst(t *testing.T) {
	workspace := t.TempDir()
	shots := [][]byte{noisyPNG(t, 1, 500), noisyPNG(t, 2, 500), noisyPNG(t, 3, 500)}
	for i, shot := range shots {
		require.NoError(t, os.WriteFile(filepath.Join(workspace, fmt.Sprintf("shot%d.png", i+1)), shot, 0o600))
	}
	// Two screenshots fit, and three don't.
	limit := base64.StdEncoding.EncodedLen(len(shots[0])) * 5 / 2
	reads, rejected := 0, 0
	agent, requests := recordingAgent(t, workspace, func(body string) (int, string) {
		if len(body) > limit {
			rejected++
			return http.StatusRequestEntityTooLarge, tooLargeBody(limit, "ai_request_too_large")
		}
		if reads < len(shots) {
			reads++
			return http.StatusOK, sseToolCall("ReadFile", map[string]string{"path": fmt.Sprintf("shot%d.png", reads)})
		}
		return http.StatusOK, seenReply
	})

	_, err := agent.RunTurn(t.Context(), "check the three screenshots")
	require.NoError(t, err)
	require.Equal(t, 1, rejected)
	last := (*requests)[len(*requests)-1]
	require.LessOrEqual(t, len(last), limit)
	sent, notes := requestImages(t, last)
	require.Equal(t, shots[1:], sent)
	require.Len(t, notes, 1)
	saved, err := os.ReadFile(notes[0])
	require.NoError(t, err)
	require.Equal(t, shots[0], saved)
}
