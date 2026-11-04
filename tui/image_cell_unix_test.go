//go:build !windows

package tui

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/creack/pty"
	"github.com/stretchr/testify/require"
)

// iTerm2 answers no cell size query, so an image sized on a guess leaves rows empty under it.
func TestTTYCellReadsTheWindowsPixelSize(t *testing.T) {
	ptmx, tty, err := pty.Open()
	require.NoError(t, err)
	t.Cleanup(func() { _ = ptmx.Close(); _ = tty.Close() })

	require.NoError(t, pty.Setsize(tty, &pty.Winsize{Rows: 52, Cols: 161, X: 2254, Y: 1768}))
	cell, ok := ttyCell(tty)
	require.True(t, ok)
	require.Equal(t, image.Pt(14, 34), cell)

	require.NoError(t, pty.Setsize(tty, &pty.Winsize{Rows: 52, Cols: 161}))
	_, ok = ttyCell(tty)
	require.False(t, ok, "a terminal that reports no pixels keeps the CSI 16 t answer")
}

// The CSI 16 t answer lands after startup and is never asked again, so it must not outrank a winsize that tracks resizes.
func TestCellSizeAnswerYieldsToTheWinsize(t *testing.T) {
	ptmx, tty, err := pty.Open()
	require.NoError(t, err)
	t.Cleanup(func() { _ = ptmx.Close(); _ = tty.Close() })
	require.NoError(t, pty.Setsize(tty, &pty.Winsize{Rows: 52, Cols: 161, X: 2254, Y: 1768}))

	m := NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}, ImageOutput: NewImageOutput(tty)})
	require.False(t, m.updateImageCapabilities(uv.CellSizeEvent{Width: 10, Height: 20}))
	_, cell := m.imageOutput.geometry()
	require.Equal(t, image.Pt(14, 34), cell)

	require.NoError(t, pty.Setsize(tty, &pty.Winsize{Rows: 52, Cols: 161, X: 2576, Y: 2080}))
	m.updateImageCapabilities(tea.WindowSizeMsg{Width: 161, Height: 52})
	_, cell = m.imageOutput.geometry()
	require.Equal(t, image.Pt(16, 40), cell)
}
