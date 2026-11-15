package code

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

// countedConn counts what a reader was sent, as it crossed the wire.
type countedConn struct {
	net.Conn
	read *atomic.Int64
}

func (c countedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

// A reader back after a gap is sent hundreds of kilobytes of what it missed, over a link that
// may be slow. Each frame is deflated on its own, so one too small to gain from it is sent as is.
func TestAFeedCompressesItsLargerFramesForAReaderThatAsks(t *testing.T) {
	s, srv := newTestServer(t)
	seedSession(t, "20240101-000000-c0c0", "watch me")
	ls := &liveSession{
		id:        "20240101-000000-c0c0",
		server:    s,
		watchers:  map[chan serverapi.StreamEvent]struct{}{},
		approvals: map[string]*pendingApproval{},
	}
	s.mu.Lock()
	s.sessions[ls.id] = ls
	s.mu.Unlock()
	small := serverapi.StreamEvent{Type: "chunk", Content: "Hello"}
	large := serverapi.StreamEvent{Type: "tool_end", Name: "Bash", Result: strings.Repeat("ok  	example.org/project/tools/command/cli	0.012s\n", 400)}
	sizeOf := func(ev serverapi.StreamEvent, seq int64) int {
		ev.Seq = seq
		data, err := json.Marshal(ev)
		require.NoError(t, err)
		return len(data)
	}
	require.Less(t, sizeOf(small, 1), serverapi.FeedCompressFrom)

	for name, asks := range map[string]bool{"a reader that asks": true, "a reader that does not": false} {
		t.Run(name, func(t *testing.T) {
			var wire atomic.Int64
			dialer := websocket.Dialer{
				EnableCompression: asks,
				NetDialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
					return countedConn{conn, &wire}, err
				},
			}
			// From where the feed stands, so nothing is replayed ahead of what is measured.
			ls.mu.Lock()
			after := ls.seq
			ls.mu.Unlock()
			conn, resp, err := dialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/sessions/"+ls.id+"/events?after="+strconv.FormatInt(after, 10), nil)
			if resp != nil {
				defer resp.Body.Close()
			}
			require.NoError(t, err)
			defer conn.Close()
			// What one event weighed on the wire, and that it arrived whole.
			sent := func(ev serverapi.StreamEvent) (onWire, asSent int) {
				t.Helper()
				require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
				before := wire.Load()
				ls.emit(ev)
				var got serverapi.StreamEvent
				for got.Type != ev.Type {
					require.NoError(t, conn.ReadJSON(&got))
				}
				require.Equal(t, ev.Content, got.Content)
				require.Equal(t, ev.Result, got.Result)
				return int(wire.Load() - before), sizeOf(ev, got.Seq)
			}

			onWire, asSent := sent(small)
			require.GreaterOrEqual(t, onWire, asSent, "a small frame is sent as it is")
			onWire, asSent = sent(large)
			if asks {
				require.Less(t, onWire, asSent/4, "a large frame is deflated")
			} else {
				require.GreaterOrEqual(t, onWire, asSent)
			}
			// A small frame after a large one is plain again.
			onWire, asSent = sent(small)
			require.GreaterOrEqual(t, onWire, asSent)
		})
	}
}
