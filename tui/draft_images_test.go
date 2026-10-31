package tui

import (
	"bytes"
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func draftPreviewModel(t *testing.T, count int) FSModel {
	t.Helper()
	out := &ImageOutput{writer: &bytes.Buffer{}, protocol: graphicsSixel, cell: image.Pt(8, 16)}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}, ImageOutput: out}), 80, 28)
	img := previewFixture(t)
	for range count {
		next, _ := m.Update(clipboardImageMsg{data: img.Data, mime: img.Mime})
		m = next.(FSModel)
	}
	return m
}

func TestDraftImagePreviewBeforeSend(t *testing.T) {
	m := draftPreviewModel(t, 2)
	require.Empty(t, m.cur().items)
	placements := m.imagePlacements()
	require.Len(t, placements, 2)
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	for i, p := range placements {
		require.Same(t, m.composer.images[[]string{"[Image #1]", "[Image #2]"}[i]].preview, p.item)
		require.GreaterOrEqual(t, p.y, m.transcript.vp.Height())
		require.LessOrEqual(t, p.y+p.rows, m.inputBoxTop)
		require.LessOrEqual(t, p.rows, 5)
		require.Equal(t, p.x, strings.Index(lines[p.y-1], []string{"[Image #1]", "[Image #2]"}[i]))
	}
	require.Equal(t, placements[0].x+max(ansi.StringWidth("[Image #1]"), placements[0].cols)+2, placements[1].x)
	_, ok := m.screenToInputCell(3, m.inputBoxTop+1, false)
	require.True(t, ok)
	_, ok = m.screenToInputCell(3, placements[0].y, false)
	require.False(t, ok)
}

func TestDraftImagePreviewFollowsTokensAndClears(t *testing.T) {
	m := draftPreviewModel(t, 3)
	first, third := m.composer.images["[Image #1]"], m.composer.images["[Image #3]"]
	m.composer.setValue("Compare [Image #3] with [Image #1], then [Image #3]. Ignore [Image #900].")
	m.relayout()
	placements := m.imagePlacements()
	require.Len(t, placements, 2)
	require.Same(t, third.preview, placements[0].item)
	require.Same(t, first.preview, placements[1].item)
	m.composer.setValue("Only [Image #1]")
	m.relayout()
	require.Len(t, m.imagePlacements(), 1)
	require.Same(t, first.preview, m.imagePlacements()[0].item)
	require.NotContains(t, ansi.Strip(m.footerCache), "[Image #3]")
	next, _ := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = next.(FSModel)
	require.Empty(t, m.imagePlacements())
	require.NotContains(t, ansi.Strip(m.footerCache), "[Image #1]")
}

func TestDraftImagePreviewPagingAndResize(t *testing.T) {
	m := sizedFS(t, draftPreviewModel(t, 4), 43, 24)
	require.Len(t, m.imagePlacements(), 1)
	require.Same(t, m.composer.images["[Image #4]"].preview, m.imagePlacements()[0].item)
	require.Contains(t, ansi.Strip(m.footerCache), "4–4 of 4 · alt+i for more")
	for _, placeholder := range []string{"[Image #1]", "[Image #2]", "[Image #3]", "[Image #4]"} {
		next, _ := m.Update(tea.KeyPressMsg{Code: 'i', Mod: tea.ModAlt})
		m = next.(FSModel)
		require.Same(t, m.composer.images[placeholder].preview, m.imagePlacements()[0].item)
	}
	m = sizedFS(t, m, 120, 28)
	require.Len(t, m.imagePlacements(), 4)
	require.Empty(t, m.nextDraftImage)
	for _, size := range []image.Point{image.Pt(24, 12), image.Pt(10, 10), image.Pt(8, 8), image.Pt(4, 8)} {
		m = sizedFS(t, m, size.X, size.Y)
		for _, p := range m.imagePlacements() {
			require.LessOrEqual(t, p.x+p.cols, m.width)
			require.LessOrEqual(t, p.y+p.rows, m.inputBoxTop)
		}
		for _, p := range m.draftImagePlacements {
			label := strings.Split(m.footerCache, "\n")[p.y-1]
			require.LessOrEqual(t, ansi.StringWidth(label), m.width)
		}
	}
}

func TestDraftImagePreviewFallbackAndSurface(t *testing.T) {
	m := draftPreviewModel(t, 1)
	m.imageOutput.protocol = graphicsNone
	m.relayout()
	require.Empty(t, m.imagePlacements())
	require.Contains(t, ansi.Strip(m.footerCache), "[Image #1]")
	m.imageOutput.protocol = graphicsSixel
	m.host.open(&fakeSurface{name: "panel"})
	m.relayout()
	require.Empty(t, m.imagePlacements())
	require.NotContains(t, ansi.Strip(m.footerCache), "[Image #1]")
}

func TestDraftImagePreviewStaysWithSessionDraft(t *testing.T) {
	m := draftPreviewModel(t, 1)
	preview := m.imagePlacements()[0].item
	child := &agentSession{id: "task-1", name: "analysis", agent: &stubAgent{}}
	m.sessions = append(m.sessions, child)
	m.sessionByID[child.id] = child
	m.switchSession(1)
	m.relayout()
	require.Empty(t, m.imagePlacements())
	m.switchSession(0)
	m.relayout()
	require.Len(t, m.imagePlacements(), 1)
	require.Same(t, preview, m.imagePlacements()[0].item)
}

func TestDraftImagePreviewSendPreservesAttachment(t *testing.T) {
	m := draftPreviewModel(t, 1)
	attachment := m.composer.images["[Image #1]"]
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = deliverStart(t, next.(FSModel), cmd)
	require.Empty(t, m.draftImagePlacements)
	require.Empty(t, m.composer.images)
	require.Empty(t, m.composer.value())
	stub := m.agent.(*stubAgent)
	require.Len(t, stub.turnImages, 1)
	require.Equal(t, []ImageAttachment{attachment}, stub.turnImages[0])
	require.IsType(t, &imageItem{}, m.cur().items[1])
	require.Len(t, m.imagePlacements(), 1)
	require.Less(t, m.imagePlacements()[0].y, m.transcript.vp.Height())
}
