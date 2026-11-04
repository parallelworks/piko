package tui

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

func previewFixture(t *testing.T) serverapi.ImageContent {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, 160, 240))
	for y := range 240 {
		for x := range 160 {
			im.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, im))
	return serverapi.ImageContent{Mime: "image/png", Data: buf.Bytes()}
}

func previewModel(t *testing.T, protocol graphicsProtocol) FSModel {
	t.Helper()
	out := &ImageOutput{writer: &bytes.Buffer{}, protocol: protocol, cell: image.Pt(8, 16)}
	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}, ImageOutput: out})
	m.cur().items = appendImageItems([]transcriptItem{&userItem{text: "Show the throughput chart"}}, []serverapi.ImageContent{previewFixture(t)})
	m = sizedFS(t, m, 80, 28)
	m.rebuild()
	m.relayout()
	return m
}

func TestImagePreviewLayoutAndFallback(t *testing.T) {
	m := previewModel(t, graphicsKitty)
	placements := m.imagePlacements()
	require.Len(t, placements, 1)
	require.LessOrEqual(t, placements[0].rows, 12)
	require.LessOrEqual(t, placements[0].cols, 60)
	require.LessOrEqual(t, placements[0].y+placements[0].rows, m.transcript.vp.Height())
	fallback := previewModel(t, graphicsNone)
	require.Empty(t, fallback.imagePlacements())
	require.Contains(t, ansi.Strip(fallback.View().Content), "Image · 160 × 240")
	require.Empty(t, appendImageItems(nil, []serverapi.ImageContent{{Data: []byte("invalid")}}))
}

func TestImagePreviewClipsAtViewportAndClearsForAnotherSession(t *testing.T) {
	m := previewModel(t, graphicsKitty)
	m.cur().items = append(m.cur().items, &noticeItem{text: strings.Repeat("More output\n", 35)})
	m.rebuild()
	m.transcript.scrollTo(0)
	require.NotEmpty(t, m.imagePlacements())
	m.syncImages()
	m.View()
	start := m.imagePlacements()[0].y
	m.transcript.scrollTo(start + 4)
	placements := m.imagePlacements()
	require.Len(t, placements, 1)
	require.Positive(t, placements[0].skip)
	require.GreaterOrEqual(t, placements[0].y, 0)
	m.transcript.jumpToBottom()
	require.Empty(t, m.imagePlacements())
	m.transcript.jumpToTop()
	require.NotEmpty(t, m.imagePlacements())
	m.cur().items = []transcriptItem{&userItem{text: "Another conversation"}}
	m.rebuild()
	require.Empty(t, m.imagePlacements())
}

func TestImagePreviewHistoryAndLiveEvents(t *testing.T) {
	img := previewFixture(t)
	history := []HistoryItem{
		{Kind: "tool_call", ToolName: "ReadFile", ToolArgs: `{"path":"throughput.png"}`},
		{Kind: "tool_result", Text: "Read image throughput.png", Images: []serverapi.ImageContent{img}},
	}
	items := buildTranscriptItems(history, "model", "you", 76, "", nil)
	require.IsType(t, &imageItem{}, items[len(items)-1])
	m := previewModel(t, graphicsKitty)
	m.cur().events = make(chan any)
	next, cmd := m.Update(agentImagesMsg{Session: rootSessionID, Images: []serverapi.ImageContent{img}})
	updated := next.(FSModel)
	require.NotNil(t, cmd)
	require.IsType(t, &imageItem{}, updated.cur().items[len(updated.cur().items)-1])
}

func TestImageEventReachesTranscriptPump(t *testing.T) {
	images := []serverapi.ImageContent{previewFixture(t)}
	msg := agentEventMsg(testStreamEvent{typ: "images", images: images}, rootSessionID)
	require.Equal(t, agentImagesMsg{Images: images, Session: rootSessionID}, msg)
}

func TestImagePreviewRemovedWithUnreadPrompt(t *testing.T) {
	m := previewModel(t, graphicsKitty)
	prompt := m.cur().items[0].(*userItem)
	m.takeBackPrompt(m.cur(), &unreadPrompt{item: prompt})
	require.Empty(t, m.cur().items)
}

func TestImageCapabilitiesRespectMultiplexersAndCellSize(t *testing.T) {
	m := previewModel(t, graphicsNone)
	require.True(t, m.updateImageCapabilities(uv.PrimaryDeviceAttributesEvent{4}))
	protocol, _ := m.imageOutput.geometry()
	require.Equal(t, graphicsSixel, protocol)
	require.True(t, m.updateImageCapabilities(uv.CellSizeEvent{Width: 10, Height: 20}))
	_, cell := m.imageOutput.geometry()
	require.Equal(t, image.Pt(10, 20), cell)
	m.imageOutput.blocked = true
	m.imageOutput.protocol = graphicsNone
	require.False(t, m.updateImageCapabilities(uv.PrimaryDeviceAttributesEvent{4}))
	require.False(t, m.updateImageCapabilities(uv.CellSizeEvent{Width: 0, Height: 20}))
}

func TestImageOutputRepaintsAndReleasesGraphics(t *testing.T) {
	erase := regexp.MustCompile(`\x1b\[\d+X`)
	for name, protocol := range map[string]graphicsProtocol{"kitty": graphicsKitty, "sixel": graphicsSixel, "iterm": graphicsITerm} {
		t.Run(name, func(t *testing.T) {
			m := previewModel(t, protocol)
			out := m.imageOutput
			buf := out.writer.(*bytes.Buffer)
			placements := m.imagePlacements()
			out.setFrame(placements, nil, m.width, m.height)
			_, err := out.Write([]byte(ansi.SetModeAltScreenSaveCursor + "text frame"))
			require.NoError(t, err)
			switch protocol {
			case graphicsKitty:
				require.Contains(t, buf.String(), "f=100")
				require.Contains(t, buf.String(), "a=p")
			case graphicsSixel:
				require.Contains(t, buf.String(), "\x1bP0;1q")
			case graphicsITerm:
				require.Contains(t, buf.String(), "\x1b]1337;File=inline=1;name=aW1hZ2UucG5n;size=")
				require.Contains(t, buf.String(), fmt.Sprintf(";width=%d;height=%d:", placements[0].cols, placements[0].rows))
			}
			buf.Reset()
			_, err = out.Write([]byte("next frame"))
			require.NoError(t, err)
			require.NotRegexp(t, erase, buf.String())
			require.NotContains(t, buf.String(), "a=d")
			if protocol == graphicsKitty {
				require.NotContains(t, buf.String(), "f=100")
				require.Contains(t, buf.String(), "a=p")
			}
			buf.Reset()
			out.setFrame(nil, nil, m.width, m.height)
			_, err = out.Write([]byte("frame without images"))
			require.NoError(t, err)
			if protocol == graphicsKitty {
				require.Contains(t, buf.String(), "d=I")
			} else {
				require.Regexp(t, erase, buf.String())
			}
			out.setFrame(placements, nil, m.width, m.height)
			_, err = out.Write([]byte("images again"))
			require.NoError(t, err)
			buf.Reset()
			_, err = out.Write([]byte(ansi.ResetModeAltScreenSaveCursor))
			require.NoError(t, err)
			require.Empty(t, out.previous)
			require.Empty(t, out.encoded)
			if protocol == graphicsKitty {
				require.Contains(t, buf.String(), "d=I")
				require.NotContains(t, buf.String(), "a=p")
			}
		})
	}
}

func TestImageFrameCommitsWithItsView(t *testing.T) {
	m := previewModel(t, graphicsKitty)
	next, cmd := m.Update(tea.WindowSizeMsg{Width: 80, Height: 28})
	m = next.(FSModel)
	require.NotNil(t, cmd)
	require.Empty(t, m.imageOutput.frame)
	m.View()
	require.Equal(t, m.imagePlacements(), m.imageOutput.frame)
}

func TestImageRowsRepaintWhenAnotherSliceOccupiesThem(t *testing.T) {
	m := previewModel(t, graphicsITerm)
	im := m.cur().items[len(m.cur().items)-1].(*imageItem)
	rows := im.render(m.width)
	require.Len(t, rows, im.rows+1)
	require.NotEqual(t, rows[1], rows[2])
	require.Equal(t, ansi.StringWidth(rows[1]), im.cols+4)
	require.Empty(t, strings.TrimSpace(ansi.Strip(rows[1])))
	other := appendImageItems(nil, []serverapi.ImageContent{previewFixture(t)})[0].(*imageItem)
	other.cols, other.rows, other.pixels = im.cols, im.rows, im.pixels
	require.NotEqual(t, rows[1], other.render(m.width)[1])
}

func TestCellImagesEraseBeforeLinesScroll(t *testing.T) {
	erase := regexp.MustCompile(`\x1b\[\d+X`)
	for name, protocol := range map[string]graphicsProtocol{"sixel": graphicsSixel, "iterm": graphicsITerm} {
		t.Run(name, func(t *testing.T) {
			m := previewModel(t, protocol)
			out := m.imageOutput
			buf := out.writer.(*bytes.Buffer)
			out.setFrame(m.imagePlacements(), nil, m.width, m.height)
			_, err := out.Write([]byte(ansi.SetModeAltScreenSaveCursor + "text frame"))
			require.NoError(t, err)
			for _, scroll := range []string{ansi.ScrollUp(2), ansi.DeleteLine(1), ansi.InsertLine(3), ansi.ReverseIndex} {
				buf.Reset()
				_, err = out.Write([]byte(scroll + "scrolled frame"))
				require.NoError(t, err)
				written := buf.String()
				require.Regexp(t, erase, written)
				require.Less(t, erase.FindStringIndex(written)[0], strings.Index(written, scroll))
			}
		})
	}
}

// Every frame resending a whole bitmap floods a slow link until it drops bytes mid-sequence and the payload prints as text.
func TestCellImagesResendOnlyWhenTheFrameMayCoverThem(t *testing.T) {
	for name, protocol := range map[string]graphicsProtocol{"sixel": graphicsSixel, "iterm": graphicsITerm} {
		t.Run(name, func(t *testing.T) {
			marker := map[graphicsProtocol]string{graphicsSixel: "\x1bP0;1q", graphicsITerm: "\x1b]1337;File="}[protocol]
			m := previewModel(t, protocol)
			m.syncImages()
			out := m.imageOutput
			buf := out.writer.(*bytes.Buffer)
			write := func(p string) bool {
				t.Helper()
				buf.Reset()
				_, err := out.Write([]byte(p))
				require.NoError(t, err)
				return strings.Contains(buf.String(), marker)
			}
			m.View()
			require.True(t, write(ansi.SetModeAltScreenSaveCursor+"first frame"))
			require.True(t, write("the view that set the frame"), "a flush can carry the view before the frame's")
			m.View()
			require.False(t, write("spinner frame"), "an image the frame left alone was sent again")

			placements, under := out.frame, out.under[0]
			out.setFrame(placements, []uint64{under + 1}, m.width, m.height)
			require.True(t, write("the view before the selection"))
			require.True(t, write("a selection painted over the image"), "the text under the image changed on this write")
			require.False(t, write("spinner frame"))
			require.True(t, write(ansi.EraseEntireScreen+"full repaint"))
			require.True(t, write(ansi.EraseScreenBelow+"bottom cleared"))
			require.True(t, write(ansi.SetTopBottomMargins(1, 10)+"\nregion scrolled"))
		})
	}
}

func TestImageSitsUnderTheStepThatMadeIt(t *testing.T) {
	m := previewModel(t, graphicsITerm)
	label := contentRow(t, m, "Image · 160 × 240")
	require.Equal(t, "Show the throughput chart", strings.TrimSpace(strings.TrimPrefix(m.transcript.plainFull[label-1], ">")))
}

func TestImagePreviewSmallWindow(t *testing.T) {
	m := previewModel(t, graphicsSixel)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 24, Height: 12})
	m = next.(FSModel)
	m.rebuild()
	for _, p := range m.imagePlacements() {
		require.LessOrEqual(t, p.x+p.cols, m.width)
		require.LessOrEqual(t, p.y+p.rows, m.transcript.vp.Height())
	}
}

func TestITermImageStaysUnderTheTerminalsSequenceLimit(t *testing.T) {
	noise := image.NewNRGBA(image.Rect(0, 0, 640, 480))
	_, _ = rand.NewChaCha8([32]byte{}).Read(noise.Pix)
	out := &ImageOutput{protocol: graphicsITerm}
	item := &imageItem{bitmap: noise, id: 1}
	bounds := func(place imagePlacement) image.Rectangle {
		encoded := out.encode(place)
		require.Less(t, len(encoded), 1<<20, "iTerm2 prints the rest of a longer sequence as text")
		header, body, ok := strings.Cut(strings.TrimSuffix(encoded, "\a"), ":")
		require.True(t, ok)
		require.Contains(t, header, fmt.Sprintf(";width=%d;height=%d", place.cols, place.rows))
		data, err := base64.StdEncoding.DecodeString(body)
		require.NoError(t, err)
		require.Contains(t, header, fmt.Sprintf(";size=%d;", len(data)))
		decoded, err := png.Decode(bytes.NewReader(data))
		require.NoError(t, err)
		return decoded.Bounds()
	}

	full := bounds(imagePlacement{item: item, pixels: image.Pt(640, 480), rows: 12, cols: 60, cellHeight: 40})
	require.Less(t, full.Dx(), 640)
	require.InDelta(t, 4.0/3, float64(full.Dx())/float64(full.Dy()), 0.02)
	scrolled := bounds(imagePlacement{item: item, pixels: image.Pt(640, 480), skip: 6, rows: 6, cols: 60, cellHeight: 40})
	require.Equal(t, full.Dx(), scrolled.Dx(), "a partly scrolled image keeps its resolution")
	require.InDelta(t, full.Dy()/2, scrolled.Dy(), 1)
}
