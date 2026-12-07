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
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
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
	items := buildTranscriptItems(history, 76, "", nil)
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
	m.handBack(m.cur(), &unreadPrompt{item: prompt}, nil)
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

func TestKittyImageScrollsWithoutDeletingOrResending(t *testing.T) {
	m := previewModel(t, graphicsKitty)
	m.cur().items = append(m.cur().items, &noticeItem{text: strings.Repeat("More output\n", 35)})
	m.rebuild()
	m.transcript.scrollTo(0)
	out := m.imageOutput
	buf := out.writer.(*bytes.Buffer)
	write := func(p string) string {
		t.Helper()
		out.setFrame(m.imagePlacements(), nil, m.width, m.height)
		buf.Reset()
		_, err := out.Write([]byte(p))
		require.NoError(t, err)
		return buf.String()
	}
	require.Contains(t, write(ansi.SetModeAltScreenSaveCursor+"text frame"), "f=100")
	whole := m.imagePlacements()[0]
	for _, offset := range []int{1, whole.y + 3} {
		m.transcript.scrollTo(offset)
		place := m.imagePlacements()[0]
		written := write(ansi.ScrollUp(1) + "scrolled frame")
		require.NotContains(t, written, "a=d")
		require.NotContains(t, written, "f=100")
		require.Contains(t, written, fmt.Sprintf("\x1b[%d;%dH", place.y+1, place.x+1))
		require.Contains(t, written, "p=1")
		if offset > 1 {
			require.Positive(t, place.skip)
			require.Contains(t, written, fmt.Sprintf("y=%d", place.skip*place.cellHeight))
		}
	}
	require.Contains(t, write(ansi.EraseEntireScreen+"cleared frame"), "f=100")
	m.transcript.jumpToBottom()
	require.Contains(t, write("frame without the image"), "d=I")
	m.transcript.scrollTo(0)
	require.Contains(t, write("image back in view"), "f=100")
}

func TestImageRedrawsShareTheTextFramesSynchronizedUpdate(t *testing.T) {
	bsu, esu := ansi.SetModeSynchronizedOutput, ansi.ResetModeSynchronizedOutput
	for name, protocol := range map[string]graphicsProtocol{"kitty": graphicsKitty, "sixel": graphicsSixel, "iterm": graphicsITerm} {
		t.Run(name, func(t *testing.T) {
			m := previewModel(t, protocol)
			m.cur().items = append(m.cur().items, &noticeItem{text: strings.Repeat("More output\n", 35)})
			m.rebuild()
			m.transcript.scrollTo(0)
			out := m.imageOutput
			buf := out.writer.(*bytes.Buffer)
			out.setFrame(m.imagePlacements(), nil, m.width, m.height)
			_, err := out.Write([]byte(ansi.SetModeAltScreenSaveCursor + "text frame"))
			require.NoError(t, err)
			m.transcript.scrollTo(1)
			out.setFrame(m.imagePlacements(), nil, m.width, m.height)
			buf.Reset()
			_, err = out.Write([]byte(bsu + ansi.ScrollUp(2) + "scrolled frame" + esu))
			require.NoError(t, err)
			written := buf.String()
			require.True(t, strings.HasPrefix(written, bsu))
			require.True(t, strings.HasSuffix(written, esu))
			require.Equal(t, 1, strings.Count(written, esu))
			require.Less(t, strings.Index(written, "scrolled frame"), strings.LastIndex(written, "\x1b7"))
		})
	}
}

func TestImagePreviewsRefreshOnFocusWithoutTextChanges(t *testing.T) {
	for name, protocol := range map[string]graphicsProtocol{"kitty": graphicsKitty, "sixel": graphicsSixel, "iterm": graphicsITerm} {
		for _, draft := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/draft=%v", name, draft), func(t *testing.T) {
				m := previewModel(t, protocol)
				if draft {
					m = draftPreviewModel(t, 1)
					m.imageOutput.protocol = protocol
				}
				m.recap.setEnabled(false)
				render, write := iTermFrames(t, &m)
				payload := map[graphicsProtocol]string{graphicsKitty: "f=100", graphicsSixel: "\x1bP0;1q", graphicsITerm: "\x1b]1337;File="}[protocol]
				require.Contains(t, write(render()), payload)
				write("\x1b7\x1b8")
				require.NotContains(t, write("\x1b7\x1b8"), payload)

				for range 2 {
					m, _ = updated(m, tea.BlurMsg{})
					var cmd tea.Cmd
					m, cmd = updated(m, tea.FocusMsg{})
					require.Empty(t, render(), "the text view should not need a repaint")
					msgs := collectCmdMsgs(cmd)
					require.Len(t, msgs, 1, "an unchanged view needs an explicit output write")
					raw, ok := msgs[0].(tea.RawMsg)
					require.True(t, ok, "focus refresh command returned %T", msgs[0])
					written := write(fmt.Sprint(raw.Msg))
					require.Contains(t, written, payload)
					require.NotRegexp(t, `\x1b\[\d*[JKX]`, written, "refresh must not erase the preview first")
					require.NotContains(t, write("\x1b7\x1b8"), payload, "ordinary writes should keep using the cache")
				}
			})
		}
	}
}

func TestImagePreviewsReportFocusWithoutRecaps(t *testing.T) {
	m := draftPreviewModel(t, 1)
	m.recap.setEnabled(false)
	require.True(t, m.View().ReportFocus)
	m.composer.setValue("")
	m.relayout()
	m.syncImages()
	require.False(t, m.View().ReportFocus)
	_, cmd := updated(m, tea.FocusMsg{})
	require.Empty(t, collectCmdMsgs(cmd), "no visible previews need refreshing")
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

func TestSixelImagesEraseBeforeLinesScroll(t *testing.T) {
	erase := regexp.MustCompile(`\x1b\[\d+X`)
	m := previewModel(t, graphicsSixel)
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
}

// Every frame resending a whole bitmap floods a slow link until it drops bytes mid-sequence and the payload prints as text.
func TestSixelImagesResendOnlyWhenTheFrameMayCoverThem(t *testing.T) {
	m := previewModel(t, graphicsSixel)
	m.syncImages()
	out := m.imageOutput
	buf := out.writer.(*bytes.Buffer)
	write := func(p string) bool {
		t.Helper()
		buf.Reset()
		_, err := out.Write([]byte(p))
		require.NoError(t, err)
		return strings.Contains(buf.String(), "\x1bP0;1q")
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
}

func TestFullscreenRepaintResetsStaleScrollMargins(t *testing.T) {
	const width, height, oldHeight = 80, 24, 16
	var wire bytes.Buffer
	out := &ImageOutput{writer: &wire}
	r := uv.NewTerminalRenderer(out, []string{"TERM=xterm-256color"})
	r.EnterAltScreen()
	frame := uv.NewScreenBuffer(width, height)
	uv.NewStyledString(strings.Repeat("transcript\n", height-1)+"status").Draw(frame, frame.Bounds())
	r.Render(frame.RenderBuffer)
	require.NoError(t, r.Flush())
	require.True(t, out.active)

	term := newCellScreen()
	term.resize(width, height)
	term.feed(wire.Bytes())
	// The terminal grew before the renderer saw the resize and restored its old margins.
	term.feed([]byte(ansi.SetTopBottomMargins(1, oldHeight)))
	wire.Reset()
	r.Erase()
	r.Render(frame.RenderBuffer)
	require.NoError(t, r.Flush())
	term.feed(wire.Bytes())
	require.True(t, term.cells[height-1][0].ink, "the footer must be drawn on the last row")
	require.Equal(t, height-1, term.bottom, "a full repaint must reset the margins in the same write")

	wire.Reset()
	leave := ansi.ResetModeAltScreenSaveCursor + ansi.CursorHomePosition + ansi.EraseEntireScreen
	n, err := out.Write([]byte(leave))
	require.NoError(t, err)
	require.Equal(t, len(leave), n)
	require.Equal(t, leave, wire.String(), "leaving the alternate screen must not reset the shell's scroll margins")
}

// iTermFrames renders each view with the cell renderer Bubble Tea flushes through, so a test writes what iTerm2 reads.
func iTermFrames(t *testing.T, m *FSModel) (render func() string, write func(text string) string) {
	t.Helper()
	var text bytes.Buffer
	r := uv.NewTerminalRenderer(&text, []string{"TERM=xterm-256color"})
	r.SetColorProfile(colorprofile.TrueColor)
	r.SetScrollOptim(true)
	r.EnterAltScreen()
	render = func() string {
		t.Helper()
		m.syncImages()
		scr := uv.NewScreenBuffer(m.width, m.height)
		uv.NewStyledString(m.View().Content).Draw(scr, scr.Bounds())
		r.Render(scr.RenderBuffer)
		require.NoError(t, r.Flush())
		defer text.Reset()
		return text.String()
	}
	buf := m.imageOutput.writer.(*bytes.Buffer)
	write = func(p string) string {
		t.Helper()
		buf.Reset()
		_, err := m.imageOutput.Write([]byte(p))
		require.NoError(t, err)
		return buf.String()
	}
	return render, write
}

func scrollingITermModel(t *testing.T) FSModel {
	t.Helper()
	m := previewModel(t, graphicsITerm)
	m.cur().items = append(m.cur().items, &noticeItem{text: strings.Repeat("More output\n", 35)})
	m.rebuild()
	m.transcript.scrollTo(0)
	return m
}

func (c cellTile) String() string {
	if c.item == nil {
		return "no image"
	}
	return fmt.Sprintf("image %d row %d col %d at %v", c.item.id, c.row, c.col, c.pixels)
}

func wantedCells(frame []imagePlacement) map[image.Point]cellTile {
	want := map[image.Point]cellTile{}
	for _, p := range frame {
		for i := range p.rows {
			for c := range p.cols {
				want[image.Pt(p.x+c, p.y+i)] = cellTile{item: p.item, pixels: p.pixels, row: p.skip + i, col: c}
			}
		}
	}
	return want
}

// iTerm2 paints an erased image before it reads the redraw, so neither the renderer nor the image layer erases a
// cell that shows the image while the image moves: a scroll carries what it can and a redraw paints over the rest.
func TestITermImageScrollsWithoutBeingErased(t *testing.T) {
	erase := regexp.MustCompile(`\x1b\[\d+X`)
	m := scrollingITermModel(t)
	render, write := iTermFrames(t, &m)
	write(render())
	for _, offset := range []int{1, 2, 4, 3, 0} {
		m.transcript.scrollTo(offset)
		replay := *m.imageOutput.cells
		replay.parser, replay.last = ansi.NewParser(), slices.Clone(replay.last)
		replay.cells = slices.Clone(replay.cells)
		for y := range replay.cells {
			replay.cells[y] = slices.Clone(replay.cells[y])
		}
		before := slices.Clone(replay.cells)
		for y := range before {
			before[y] = slices.Clone(before[y])
		}
		text := render()
		written := write(text)
		require.Len(t, erase.FindAllString(written, -1), len(erase.FindAllString(text, -1)), "the image layer erased an image it moved")
		replay.feed([]byte(text))
		want := wantedCells(m.imageOutput.frame)
		for y, row := range before {
			for x, cell := range row {
				if _, wanted := want[image.Pt(x, y)]; wanted && cell.tile.item != nil {
					require.NotNil(t, replay.cells[y][x].tile.item, "offset %d: the renderer erased the image at %d,%d", offset, x, y)
				}
			}
		}
		for at, tile := range want {
			require.Equal(t, tile.String(), m.imageOutput.cells.cells[at.Y][at.X].tile.String(), "offset %d: %v doesn't show its part of the image", offset, at)
		}
	}
}

// A flush can write the view before the one that set the frame; an image drawn there would cover that view's text and
// stay over it once the next frame's scroll carried it away.
func TestITermImageNeverCoversText(t *testing.T) {
	m := scrollingITermModel(t)
	render, write := iTermFrames(t, &m)
	text := newCellScreen()
	text.resize(m.width, m.height)
	flush := func(p string) {
		t.Helper()
		write(p)
		text.feed([]byte(p))
		for y, row := range m.imageOutput.cells.cells {
			for x, cell := range row {
				if cell.tile.item != nil {
					require.False(t, text.cells[y][x].ink, "an image covers text at %d,%d", x, y)
				}
			}
		}
	}
	flush(render())
	for _, refresh := range []bool{false, true} {
		for _, offsets := range [][2]int{{2, 4}, {6, 3}, {1, 0}} {
			m.transcript.scrollTo(offsets[0])
			earlier := render()
			m.transcript.scrollTo(offsets[1])
			later := render()
			if refresh {
				require.True(t, m.imageOutput.invalidate())
			}
			flush(earlier)
			flush(later)
			for at, tile := range wantedCells(m.imageOutput.frame) {
				require.Equal(t, tile.String(), m.imageOutput.cells.cells[at.Y][at.X].tile.String(), "offsets %v: %v", offsets, at)
			}
		}
	}
}

func TestCellScreenFollowsTheRenderersMoves(t *testing.T) {
	tile := func(row int) cellTile { return cellTile{item: &imageItem{}, row: row} }
	s := newCellScreen()
	s.resize(10, 6)
	s.feed([]byte(ansi.SetModeAltScreenSaveCursor))
	for y := range 6 {
		s.place(y, 2, 3, tile(y))
	}
	s.feed([]byte(ansi.SetTopBottomMargins(2, 5) + ansi.CursorPosition(1, 5) + "\n" + ansi.SetTopBottomMargins(1, 6)))
	require.Equal(t, 2, s.cells[1][2].tile.row, "a newline at the region's bottom scrolls it")
	require.Equal(t, 0, s.cells[0][2].tile.row, "rows above the region stay")
	require.Nil(t, s.cells[4][2].tile.item, "the scroll uncovers a blank row")
	require.Equal(t, 5, s.cells[5][2].tile.row, "rows below the region stay")

	s.feed([]byte(ansi.CursorPosition(1, 2) + ansi.InsertLine(1)))
	require.Nil(t, s.cells[1][2].tile.item)
	require.Equal(t, 2, s.cells[2][2].tile.row)

	s.feed([]byte(ansi.CursorPosition(3, 3) + ansi.EraseCharacter(1) + ansi.CursorForward(1) + "x "))
	require.Nil(t, s.cells[2][2].tile.item)
	require.False(t, s.cells[2][2].ink)
	require.True(t, s.cells[2][3].ink)
	require.False(t, s.cells[2][4].ink)
	require.Nil(t, s.cells[2][4].tile.item)

	s.feed([]byte("\x1b[48;2;1;2;3m" + ansi.CursorPosition(1, 1) + " " + "\x1b[m" + " "))
	require.True(t, s.cells[0][0].ink, "a background shows on a blank")
	require.False(t, s.cells[0][1].ink)

	s.feed([]byte(ansi.CursorPosition(9, 6) + "ab"))
	require.True(t, s.cells[5][8].ink)
	require.True(t, s.cells[5][9].ink)
	s.feed([]byte("c"))
	require.True(t, s.cells[5][0].ink, "autowrap at the bottom scrolls the next glyph onto a new line")
	require.Equal(t, 4, s.cells[3][2].tile.row)

	s.feed([]byte(ansi.CursorPosition(1, 1) + "z" + ansi.RepeatPreviousCharacter(3)))
	require.True(t, s.cells[0][3].ink)
	require.False(t, s.cells[0][4].ink)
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
