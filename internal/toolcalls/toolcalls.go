// Package toolcalls assembles streaming tool calls and reports when they are ready.
package toolcalls

import (
	"encoding/json"
	"maps"
	"slices"

	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// Accumulator tracks one reply. A delta without an index continues the latest call
// unless its ID or name starts another one.
type Accumulator struct {
	calls  map[int64]*parallelworks.ToolCall
	latest int64
	newID  func() string

	onReady func(parallelworks.ToolCall)
	whole   map[int64]parallelworks.ToolCall
	told    map[int64]bool
}

// New uses newID for calls missing a provider ID. If onReady is non-nil,
// Add reports whole calls to it once each, in call order.
func New(newID func() string, onReady func(parallelworks.ToolCall)) *Accumulator {
	a := &Accumulator{calls: make(map[int64]*parallelworks.ToolCall), newID: newID, onReady: onReady}
	if onReady != nil {
		a.whole = make(map[int64]parallelworks.ToolCall)
		a.told = make(map[int64]bool)
	}
	return a
}

// Add processes one event. Explicitly done calls take precedence over inferred
// completions from the same event, so report only after processing both.
func (a *Accumulator) Add(deltas, done []parallelworks.ToolCall) {
	for _, delta := range deltas {
		a.merge(delta)
	}
	if a.onReady == nil {
		return
	}
	for _, tc := range done {
		if tc.Index != nil && json.Valid([]byte(tc.Function.Arguments)) {
			a.whole[*tc.Index] = tc
		}
	}
	for _, idx := range slices.Sorted(maps.Keys(a.calls)) {
		if a.told[idx] {
			continue
		}
		tc, ok := a.whole[idx]
		if !ok {
			return // An incomplete or malformed call holds back later calls.
		}
		a.told[idx] = true
		a.onReady(tc)
	}
}

func (a *Accumulator) place(delta parallelworks.ToolCall) int64 {
	if delta.Index != nil {
		return *delta.Index
	}
	open := a.calls[a.latest]
	if open == nil {
		return a.latest
	}
	sameID := hasID(delta) && hasID(*open) && *delta.ID == *open.ID
	otherID := hasID(delta) && hasID(*open) && *delta.ID != *open.ID
	if otherID || !sameID && delta.Function.Name != "" && open.Function.Name != "" {
		return slices.Max(slices.Collect(maps.Keys(a.calls))) + 1
	}
	return a.latest
}

func (a *Accumulator) merge(delta parallelworks.ToolCall) {
	idx := a.place(delta)
	a.latest = idx
	if existing := a.calls[idx]; existing != nil {
		existing.Function.Arguments += delta.Function.Arguments
		if hasID(delta) && !hasID(*existing) {
			existing.ID = delta.ID
		}
		if existing.Function.Name == "" {
			existing.Function.Name = delta.Function.Name
		}
		return
	}

	// Only opening a new call can mark earlier calls whole.
	if a.onReady != nil {
		for i, tc := range a.calls {
			if _, ok := a.whole[i]; !ok && i < idx && json.Valid([]byte(tc.Function.Arguments)) {
				a.whole[i] = a.withID(tc)
			}
		}
	}
	a.calls[idx] = &parallelworks.ToolCall{
		Index: delta.Index,
		ID:    delta.ID,
		Type:  delta.Type,
		Function: parallelworks.FunctionCall{
			Name:      delta.Function.Name,
			Arguments: delta.Function.Arguments,
		},
	}
}

func hasID(tc parallelworks.ToolCall) bool { return tc.ID != nil && *tc.ID != "" }

// Assign the ID before reporting a call so Complete returns that same ID.
func (a *Accumulator) withID(tc *parallelworks.ToolCall) parallelworks.ToolCall {
	if !hasID(*tc) {
		tc.ID = new(a.newID())
	}
	return *tc
}

// Complete returns the calls assembled from deltas in index order, including
// partial calls if the stream ended early. It does not trigger onReady.
func (a *Accumulator) Complete() []parallelworks.ToolCall {
	if len(a.calls) == 0 {
		return nil
	}
	result := make([]parallelworks.ToolCall, 0, len(a.calls))
	for _, idx := range slices.Sorted(maps.Keys(a.calls)) {
		result = append(result, a.withID(a.calls[idx]))
	}
	return result
}
