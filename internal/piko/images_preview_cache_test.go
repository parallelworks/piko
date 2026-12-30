package piko

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"net/http"
	"sync"
	"testing"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// screenshot is a PNG the size of a retina window, of panels of flat color and rows of marks
// the length of words, as a page of an app is. seed tells one from another.
func screenshot(tb testing.TB, seed uint64) []byte {
	tb.Helper()
	return screenshots(tb, seed)[0]
}

// screenshots draws each seed's screenshot at once, since encoding one takes a second under -race.
func screenshots(tb testing.TB, seeds ...uint64) [][]byte {
	tb.Helper()
	shots := make([][]byte, len(seeds))
	errs := make([]error, len(seeds))
	var drawing sync.WaitGroup
	for i, seed := range seeds {
		drawing.Go(func() { shots[i], errs[i] = drawScreenshot(seed) })
	}
	drawing.Wait()
	if err := errors.Join(errs...); err != nil {
		tb.Fatal(err)
	}
	return shots
}

func drawScreenshot(seed uint64) ([]byte, error) {
	const width, height = 2880, 1800
	rng := rand.New(rand.NewPCG(seed, 1))
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	// One row set pixel by pixel and copied down: per-pixel writes cost seconds under -race.
	fill := func(r image.Rectangle, c color.RGBA) {
		row := img.Pix[img.PixOffset(r.Min.X, r.Min.Y):img.PixOffset(r.Max.X, r.Min.Y)]
		for i := 0; i < len(row); i += 4 {
			row[i], row[i+1], row[i+2], row[i+3] = c.R, c.G, c.B, c.A
		}
		for y := r.Min.Y + 1; y < r.Max.Y; y++ {
			copy(img.Pix[img.PixOffset(r.Min.X, y):], row)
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
		return nil, err
	}
	return buf.Bytes(), nil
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
	seeds := make([]uint64, count)
	for i := range seeds {
		seeds[i] = uint64(i)
	}
	shots := screenshots(tb, seeds...)
	for i := range count {
		call := fmt.Sprintf("call_%d", i)
		ls.agent.appendMessage(parallelworks.ChatMessage{
			Role: "assistant",
			ToolCalls: []parallelworks.ToolCall{{
				ID:       &call,
				Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: fmt.Sprintf(`{"path":"shots/page-%d.png"}`, i)},
			}},
		})
		ls.agent.appendMessage(parallelworks.ChatMessage{Role: "tool", ToolCallID: &call, Content: []chatcontent.Part{
			{Type: "text", Text: "Read image"},
			{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(shots[i])}},
		}})
	}
	return id
}

func TestAnImagesPreviewIsFittedOnce(t *testing.T) {
	shot := []modelimage.Attachment{{Mime: "image/png", Data: screenshot(t, 101)}}
	first := imagePreviews(shot)
	require.Len(t, first, 1)
	require.Less(t, len(first[0].Data), len(shot[0].Data), "a screenshot's preview is smaller than it")

	again := imagePreviews(shot)
	require.Equal(t, first, again)
	require.Same(t, &first[0].Data[0], &again[0].Data[0], "the preview shown again is the one fitted the first time")

	// The same image at another place in a message keeps its preview and names its own place.
	second := imagePreviews([]modelimage.Attachment{{}, shot[0]})
	require.Len(t, second, 1)
	require.Same(t, &first[0].Data[0], &second[0].Data[0])
	require.Equal(t, serverapi.OriginalRef(shot[0].Data, 1), second[0].Ref)
}

// A reader that loads a preview by its ref holds the preview's place until it arrives.
func TestAPreviewSaysHowLargeItIs(t *testing.T) {
	previews := imagePreviews([]modelimage.Attachment{{Mime: "image/png", Data: screenshot(t, 301)}})
	require.Len(t, previews, 1)
	// 2880 by 1800, fitted within 640 on a side.
	require.Equal(t, 640, previews[0].Width)
	require.Equal(t, 400, previews[0].Height)
	cfg, err := png.DecodeConfig(bytes.NewReader(previews[0].Data))
	require.NoError(t, err)
	require.Equal(t, [2]int{cfg.Width, cfg.Height}, [2]int{previews[0].Width, previews[0].Height})

	var s appServer
	history := []serverapi.HistoryItem{{Kind: "tool_result", Images: previews}}
	s.leavePreviewsToRefs("20240101-000000-aaaa", history)
	left := history[0].Images[0]
	require.Empty(t, left.Data)
	require.Equal(t, [2]int{640, 400}, [2]int{left.Width, left.Height}, "a preview left to its ref still says how large it is")
}

func TestFittedPreviewsDropTheOldestPastTheirBudget(t *testing.T) {
	shots := screenshots(t, 201, 202, 203)
	whole := previewCache{budget: maxPreviewCacheBytes}
	sizes := make([]int, len(shots))
	errs := make([]error, len(shots))
	var fitting sync.WaitGroup
	for i, shot := range shots {
		fitting.Go(func() {
			preview, err := whole.fit(serverapi.ImageDigest(shot), shot)
			sizes[i], errs[i] = len(preview), err
		})
	}
	fitting.Wait()
	require.NoError(t, errors.Join(errs...))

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

// What reading a session costs once the session holds a dozen screenshots, as one that works
// on a page does: its transcript is read each time the session is opened. wire-bytes is what
// crosses the machine's tunnel, compressed as the platform asks for it.
func BenchmarkTranscriptWithScreenshots(b *testing.B) {
	s, srv := newTestServer(b)
	id := sessionWithScreenshots(b, s, 12)
	for _, read := range []struct{ name, query string }{
		{"previews-inline", ""},
		{"previews-by-ref", "?previews=" + serverapi.PreviewsByRef},
	} {
		url := srv.URL + "/v1/sessions/" + id + read.query
		wireGet(b, url, true, true)
		b.Run(read.name, func(b *testing.B) {
			var wire int
			for b.Loop() {
				_, sent, _ := wireGet(b, url, true, true)
				wire = len(sent)
			}
			b.ReportMetric(float64(wire), "wire-bytes")
		})
	}
}

func TestATranscriptCanLeaveItsPreviewsToTheirRefs(t *testing.T) {
	s, srv := newTestServer(t)
	id := sessionWithScreenshots(t, s, 3)
	transcript := srv.URL + "/v1/sessions/" + id
	previewOf := func(ref string) (int, []byte) {
		return do(t, http.MethodGet, transcript+"/images/"+ref+"?preview=true", nil)
	}
	images := func(detail serverapi.SessionDetail) []serverapi.ImageContent {
		var all []serverapi.ImageContent
		for _, item := range detail.History {
			all = append(all, item.Images...)
		}
		return all
	}

	inline := getJSON[serverapi.SessionDetail](t, transcript)
	byRef := getJSON[serverapi.SessionDetail](t, transcript+"?previews="+serverapi.PreviewsByRef)
	require.Len(t, images(inline), 3)
	require.Len(t, byRef.History, len(inline.History))
	for i, image := range images(byRef) {
		sent := images(inline)[i]
		require.NotEmpty(t, sent.Data)
		require.Empty(t, image.Data, "image %d is left to its ref", i)
		image.Data = sent.Data
		require.Equal(t, sent, image, "image %d says what it did, but for its preview", i)

		status, preview := previewOf(image.Ref)
		require.Equal(t, http.StatusOK, status, "%s", preview)
		require.Equal(t, sent.Data, preview, "the ref serves the preview the transcript would have carried")
		status, original := do(t, http.MethodGet, transcript+"/images/"+image.Ref, nil)
		require.Equal(t, http.StatusOK, status)
		require.Greater(t, len(original), len(preview), "without preview=true the ref still serves the image itself")
	}
	require.Equal(t, inline, getJSON[serverapi.SessionDetail](t, transcript), "a read that asks nothing still carries every preview")

	// A daemon that has since let go of what it fitted finds the image in the session again.
	s.previewsByRef = previewsByRef{}
	fittedPreviews = previewCache{budget: maxPreviewCacheBytes}
	status, preview := previewOf(images(inline)[1].Ref)
	require.Equal(t, http.StatusOK, status, "%s", preview)
	require.Equal(t, images(inline)[1].Data, preview)

	other := serverapi.OriginalRef([]byte("an image this session never held"), 0)
	status, _ = previewOf(other)
	require.Equal(t, http.StatusNotFound, status)
}

func TestAPreviewByRefIsNotServedOnceItsSessionIsGone(t *testing.T) {
	s, srv := newTestServer(t)
	id := sessionWithScreenshots(t, s, 1)
	transcript := srv.URL + "/v1/sessions/" + id
	byRef := getJSON[serverapi.SessionDetail](t, transcript+"?previews="+serverapi.PreviewsByRef)
	ref := byRef.History[len(byRef.History)-1].Images[0].Ref
	preview := transcript + "/images/" + ref + "?preview=true"
	status, _ := do(t, http.MethodGet, preview, nil)
	require.Equal(t, http.StatusOK, status)

	s.drop(id, reasonOther)
	require.NoError(t, deleteSession(id))
	status, body := do(t, http.MethodGet, preview, nil)
	require.Equal(t, http.StatusNotFound, status, "%s", body)
}

func TestLeavingPreviewsToRefsKeepsWhatHasNoRefAndWhatTheAgentHolds(t *testing.T) {
	var s appServer
	held := []serverapi.ImageContent{
		{Mime: "image/png", Data: []byte("preview"), Ref: serverapi.OriginalRef([]byte("a"), 0)},
		{Mime: "image/png", Data: []byte("only a preview")},
	}
	history := []serverapi.HistoryItem{{Kind: "user", Text: "look"}, {Kind: "tool_result", Images: held}}
	s.leavePreviewsToRefs("20240101-000000-aaaa", history)

	require.Empty(t, history[1].Images[0].Data)
	require.Equal(t, []byte("only a preview"), history[1].Images[1].Data, "an image with no ref has nothing else to show it")
	require.Equal(t, []byte("preview"), held[0].Data, "the images an item was built from are not altered")
	require.True(t, s.previewsByRef.names("20240101-000000-aaaa", serverapi.ImageDigest([]byte("a"))))
	require.False(t, s.previewsByRef.names("20240101-000000-bbbb", serverapi.ImageDigest([]byte("a"))))
}
