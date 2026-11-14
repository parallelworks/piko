package code

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/require"
)

// screenshot is a PNG the size of a retina window, of panels of flat color and rows of marks
// the length of words, as a page of an app is. seed tells one from another.
func screenshot(tb testing.TB, seed uint64) []byte {
	tb.Helper()
	const width, height = 2880, 1800
	rng := rand.New(rand.NewPCG(seed, 1))
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	fill := func(r image.Rectangle, c color.RGBA) {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				img.SetRGBA(x, y, c)
			}
		}
	}
	fill(img.Bounds(), color.RGBA{R: 20, G: 24, B: 33, A: 255})
	fill(image.Rect(0, 0, 480, height), color.RGBA{R: 30, G: 36, B: 48, A: 255})
	for y := 60; y < height-40; y += 44 {
		for x := 40 + rng.IntN(60); x < width-200; {
			length := 30 + rng.IntN(220)
			shade := uint8(140 + rng.IntN(110))
			fill(image.Rect(x, y, min(x+length, width-40), y+18), color.RGBA{R: shade, G: shade, B: shade, A: 255})
			x += length + 14 + rng.IntN(40)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

// sessionWithScreenshots hosts a session that read count screenshots, each a tool's result.
func sessionWithScreenshots(tb testing.TB, s *appServer, count int) string {
	tb.Helper()
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: tb.TempDir(), Model: "o:p/m", RemoteControl: new(true)}, false, false)
	if err != nil {
		tb.Fatal(err)
	}
	ls.agent.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "Check each page at both widths."})
	for i := range count {
		call := fmt.Sprintf("call_%d", i)
		ls.agent.appendMessage(parallelworks.ChatMessage{
			Role: "assistant",
			ToolCalls: []parallelworks.ToolCall{{
				ID:       &call,
				Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: fmt.Sprintf(`{"path":"shots/page-%d.png"}`, i)},
			}},
		})
		ls.agent.appendMessage(parallelworks.ChatMessage{Role: "tool", ToolCallID: &call, Content: []contentPart{
			{Type: "text", Text: "Read image"},
			{Type: "image_url", ImageURL: &imageURLPart{URL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(screenshot(tb, uint64(i)))}},
		}})
	}
	return id
}

func TestAnImagesPreviewIsFittedOnce(t *testing.T) {
	shot := []ImageAttachment{{Mime: "image/png", Data: screenshot(t, 101)}}
	first := imagePreviews(shot)
	require.Len(t, first, 1)
	require.Less(t, len(first[0].Data), len(shot[0].Data), "a screenshot's preview is smaller than it")

	again := imagePreviews(shot)
	require.Equal(t, first, again)
	require.Same(t, &first[0].Data[0], &again[0].Data[0], "the preview shown again is the one fitted the first time")

	// The same image at another place in a message keeps its preview and names its own place.
	second := imagePreviews([]ImageAttachment{{}, shot[0]})
	require.Len(t, second, 1)
	require.Same(t, &first[0].Data[0], &second[0].Data[0])
	require.Equal(t, serverapi.OriginalRef(shot[0].Data, 1), second[0].Ref)
}

func TestFittedPreviewsDropTheOldestPastTheirBudget(t *testing.T) {
	shots := [][]byte{screenshot(t, 201), screenshot(t, 202), screenshot(t, 203)}
	whole := previewCache{budget: maxPreviewCacheBytes}
	sizes := make([]int, len(shots))
	for i, shot := range shots {
		preview, err := whole.fit(serverapi.ImageDigest(shot), shot)
		require.NoError(t, err)
		sizes[i] = len(preview)
	}

	// Room for the last two, not for all three.
	cache := previewCache{budget: sizes[1] + sizes[2]}
	fitted := make([][]byte, len(shots))
	fit := func(i int) []byte {
		preview, err := cache.fit(serverapi.ImageDigest(shots[i]), shots[i])
		require.NoError(t, err)
		return preview
	}
	for i := range shots {
		fitted[i] = fit(i)
	}
	for _, i := range []int{1, 2} {
		require.Same(t, &fitted[i][0], &fit(i)[0], "preview %d is kept", i)
	}
	refitted := fit(0)
	require.NotSame(t, &fitted[0][0], &refitted[0], "the oldest preview was let go, and is fitted again")
	require.Equal(t, fitted[0], refitted)
	require.LessOrEqual(t, cache.bytes, cache.budget)

	none := previewCache{}
	_, err := none.fit(serverapi.ImageDigest(shots[0]), shots[0])
	require.NoError(t, err)
	require.Empty(t, none.byDigest, "a preview over the whole budget is not kept")
}

// What reading a session costs the daemon once the session holds a dozen screenshots, as one
// that works on a page does: its transcript is read each time the session is opened.
func BenchmarkTranscriptWithScreenshots(b *testing.B) {
	s, srv := newTestServer(b)
	id := sessionWithScreenshots(b, s, 12)
	url := srv.URL + "/v1/sessions/" + id
	wireGet(b, url, true, true)
	for b.Loop() {
		wireGet(b, url, true, true)
	}
}
