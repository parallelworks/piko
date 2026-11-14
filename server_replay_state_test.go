package code

import (
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

// A reader back after a gap is sent what it missed, and on a busy session half of that is
// state snapshots each of which replaces the one before.
func TestAReplayCarriesOnlyItsLastState(t *testing.T) {
	s, _ := newTestServer(t)
	ls := &liveSession{
		id:        "20240101-000000-5151",
		server:    s,
		watchers:  map[chan serverapi.StreamEvent]struct{}{},
		approvals: map[string]*pendingApproval{},
	}
	state := func(tokens int64) serverapi.StreamEvent {
		return serverapi.StreamEvent{Type: serverapi.EventState, State: &serverapi.SessionState{InputTokens: tokens}}
	}
	// seq 1..7: chunk, state, chunk, state, tool_start, state, chunk
	for _, ev := range []serverapi.StreamEvent{
		{Type: "chunk", Content: "a"}, state(1), {Type: "chunk", Content: "b"}, state(2),
		{Type: "tool_start", Name: "Bash"}, state(3), {Type: "chunk", Content: "c"},
	} {
		ls.emit(ev)
	}
	seqs := func(replay []serverapi.StreamEvent) (all, states []int64) {
		for _, ev := range replay {
			all = append(all, ev.Seq)
			if ev.Type == serverapi.EventState {
				states = append(states, ev.Seq)
			}
		}
		return all, states
	}

	_, replay, unwatch := ls.watch(0, false)
	defer unwatch()
	all, states := seqs(replay)
	require.Equal(t, []int64{1, 3, 5, 6, 7}, all, "every other event is replayed, in order")
	require.Equal(t, []int64{6}, states)
	require.EqualValues(t, 3, replay[3].State.InputTokens, "the state replayed is the latest")

	// The last state is replayed where it happened, so a reader ends on the feed's last event.
	_, replay, unwatch = ls.watch(3, false)
	defer unwatch()
	all, _ = seqs(replay)
	require.Equal(t, []int64{5, 6, 7}, all)

	// A reader that already has the last state is sent none.
	_, replay, unwatch = ls.watch(6, false)
	defer unwatch()
	all, states = seqs(replay)
	require.Equal(t, []int64{7}, all)
	require.Empty(t, states)

	// What follows the replay is live, and every state on it arrives.
	events, replay, unwatch := ls.watch(7, false)
	defer unwatch()
	require.Empty(t, replay)
	ls.emit(state(4))
	ls.emit(state(5))
	require.EqualValues(t, 4, (<-events).State.InputTokens)
	require.EqualValues(t, 5, (<-events).State.InputTokens)
}

// A cursor older than the buffer is answered with the marker and then the buffer, whose states
// are as superseded as any other replay's.
func TestATruncatedReplayCarriesOnlyItsLastState(t *testing.T) {
	s, _ := newTestServer(t)
	ls := &liveSession{
		id:        "20240101-000000-5252",
		server:    s,
		watchers:  map[chan serverapi.StreamEvent]struct{}{},
		approvals: map[string]*pendingApproval{},
	}
	for i := range eventBufferCap + 50 {
		if i%8 == 0 {
			ls.emit(serverapi.StreamEvent{Type: serverapi.EventState, State: &serverapi.SessionState{InputTokens: int64(i)}})
			continue
		}
		ls.emit(serverapi.StreamEvent{Type: "chunk", Content: "x"})
	}
	_, replay, unwatch := ls.watch(10, false)
	defer unwatch()
	require.Equal(t, serverapi.EventReplayTruncated, replay[0].Type)
	var states, chunks int
	for _, ev := range replay[1:] {
		switch ev.Type {
		case serverapi.EventState:
			states++
			require.EqualValues(t, eventBufferCap+48, ev.State.InputTokens)
		case "chunk":
			chunks++
		}
	}
	require.Equal(t, 1, states)
	require.Equal(t, eventBufferCap-eventBufferCap/8, chunks, "no other event is left out")
	require.Equal(t, ls.seq, replay[len(replay)-1].Seq)
}
