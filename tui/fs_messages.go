package tui

import "time"

// fsBatchTickMsg fires shortly after a stream chunk to coalesce markdown
// re-renders into at most one repaint per tick.
type fsBatchTickMsg struct{}

// fsCopiedMsg reports a clipboard copy result for a transient status note.
type fsCopiedMsg struct {
	n   int
	err error
}

// reflowDebounce coalesces the burst of WindowSizeMsg events a terminal emits
// during a drag-resize so glamour re-renders the transcript once, not per pixel.
const reflowDebounce = 80 * time.Millisecond

// fsReflowMsg triggers a debounced markdown reflow; gen drops stale timers.
type fsReflowMsg struct{ gen int }
