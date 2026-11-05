package tui

import "time"

// fsBatchTickMsg coalesces a stream's markdown re-renders into at most one repaint per tick.
type fsBatchTickMsg struct{}

// edgeScrollMsg scrolls the transcript another line while a drag holds past its top or bottom edge.
type edgeScrollMsg struct{}

// reflowDebounce coalesces a drag-resize's WindowSizeMsg burst into one glamour re-render.
const reflowDebounce = 80 * time.Millisecond

// fsReflowMsg triggers a debounced markdown reflow; gen drops stale timers.
type fsReflowMsg struct{ gen int }
