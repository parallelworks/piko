package tui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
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
	require.NotNil(t, m.syncImages())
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
	for _, protocol := range []graphicsProtocol{graphicsKitty, graphicsSixel} {
		t.Run(map[graphicsProtocol]string{graphicsKitty: "kitty", graphicsSixel: "sixel"}[protocol], func(t *testing.T) {
			m := previewModel(t, protocol)
			out := m.imageOutput
			buf := out.writer.(*bytes.Buffer)
			out.setFrame(m.imagePlacements(), m.width, m.height)
			_, err := out.Write([]byte(ansi.SetModeAltScreenSaveCursor + "text frame"))
			require.NoError(t, err)
			if protocol == graphicsKitty {
				require.Contains(t, buf.String(), "f=100")
				require.Contains(t, buf.String(), "a=p")
			} else {
				require.Contains(t, buf.String(), "\x1bP0;1q")
			}
			buf.Reset()
			_, err = out.Write([]byte("next frame"))
			require.NoError(t, err)
			if protocol == graphicsKitty {
				require.NotContains(t, buf.String(), "f=100")
				require.Contains(t, buf.String(), "a=p")
			}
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
