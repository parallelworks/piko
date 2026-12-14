// Package tunnel is the client end of pw's platform tunnel (ALPN pw-tunnel/1), and the wire contract both ends share.
package tunnel

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
)

// MaxStreamWindow raises yamux's per-stream receive window above its 256 KB default so a single
// tunneled response isn't throughput-capped at ~256 KB/RTT on higher-latency links. Both tunnel
// ends read it; an un-upgraded peer keeping the default is legal, just slower.
const MaxStreamWindow = 4 << 20 // 4 MB

// WSBufferSize sizes the gorilla read/write buffers on both tunnel ends; the 1 KB default forces
// extra syscalls when relaying larger yamux frames.
const WSBufferSize = 32 * 1024

// TunnelYamuxConfig returns the yamux config both tunnel ends use: the library default with the
// receive window raised to MaxStreamWindow and yamux's own logging silenced.
func TunnelYamuxConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.MaxStreamWindowSize = MaxStreamWindow
	cfg.LogOutput = io.Discard
	return cfg
}

func ControlMessageType(raw json.RawMessage) string {
	var probe struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(raw, &probe)
	return probe.Type
}

const MessageTypeTunnelAck byte = 11 // Platform -> Cluster: Acknowledged

// ConnectPWCodeHeader bridges the stream to the named account's pw code daemon. One status line, then raw HTTP. Stable wire.
const ConnectPWCodeHeader = "CONNECT pwcode:"

const (
	StreamStatusOK       = "OK"
	StreamErrUnsupported = "unsupported"
)

// Tunnel rejection reasons: stable strings matched by agent logs and disconnect-reason UI — do not change without updating consumers.
const (
	TunnelRejectUnknownKind            = "unknown tunnel kind"
	TunnelDisplaceReasonStaleHeartbeat = "displaced-stale-heartbeat"
	TunnelDisplaceReasonOwnerChanged   = "displaced-by-other-pod"

	// Endpoint tunnel exit reasons sent to the CLI over the control stream.
	TunnelExitReasonReplaced = "replaced"
	TunnelExitReasonDeleted  = "tunnel deleted"
)

// TunnelAckMessage: Exit=true means agent must stop reconnecting and exit (prevents zombie agents after cluster disconnect).
type TunnelAckMessage struct {
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
	Exit    bool   `json:"exit,omitempty"`
	PoolOK  bool   `json:"poolOk,omitempty"`
	// AgentAliveRecorded: the platform records this existing cluster's agent-alive messages,
	// so the agent can stop sending the legacy HTTP heartbeat while the tunnel is up.
	AgentAliveRecorded bool `json:"agentAliveRecorded,omitempty"`
	// Capabilities names the agent-initiated streams this platform answers; an older platform sends none.
	Capabilities []string `json:"capabilities,omitempty"`
}

// Supports reports whether the platform that sent the ack answers the capability.
func (a TunnelAckMessage) Supports(capability string) bool {
	return slices.Contains(a.Capabilities, capability)
}

const (
	MessageTypeTunnelExit    = "tunnel-exit"
	MessageTypeTunnelGoodbye = "tunnel-goodbye"
	// MessageTypeTunnelMove asks a piko daemon to dial a new tunnel, which the platform's load balancer hands
	// another pod, before the pod it is on lets this one go.
	MessageTypeTunnelMove = "tunnel-move"
)

type TunnelExitCommand struct {
	Type   string `json:"type"` // MessageTypeTunnelExit
	Reason string `json:"reason,omitempty"`
}

// TunnelGoodbyeMessage is a pw code daemon saying its computer is going away, not dropping,
// so the platform forgets it at once instead of keeping it for a reconnect.
type TunnelGoodbyeMessage struct {
	Type string `json:"type"` // MessageTypeTunnelGoodbye
}

// TunnelCapabilityGoodbye is in the tunnel ack of a platform that reads a daemon's goodbye.
const TunnelCapabilityGoodbye = "goodbye"

// TunnelMoveMessage is the platform asking a piko daemon to move its tunnel to another pod. A daemon from before
// moves ignores it, as it does any control message it doesn't know.
type TunnelMoveMessage struct {
	Type string `json:"type"` // MessageTypeTunnelMove
}

// PrefetchedConn wraps a net.Conn whose first bytes were already buffered into a
// reader (e.g. while reading a CONNECT header); reads come from the reader, while
// writes and Close go to the underlying conn.
type PrefetchedConn struct {
	io.Reader
	net.Conn
}

func (p PrefetchedConn) Read(b []byte) (int, error) { return p.Reader.Read(b) }

// CloseWrite forwards to the embedded conn's CloseWrite when supported so a relay can
// half-close the underlying connection; otherwise it fully closes it.
func (p PrefetchedConn) CloseWrite() error {
	if cw, ok := p.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return p.Conn.Close()
}

// WsNetConn wraps a gorilla/websocket.Conn to implement net.Conn.
// This allows yamux (or any net.Conn consumer) to run over a WebSocket.
type WsNetConn struct {
	ws     *websocket.Conn
	reader io.Reader
	mu     sync.Mutex
}

var _ net.Conn = (*WsNetConn)(nil)

func NewWsNetConn(ws *websocket.Conn) *WsNetConn {
	return &WsNetConn{ws: ws}
}

func (c *WsNetConn) Read(p []byte) (int, error) {
	for {
		if c.reader != nil {
			n, err := c.reader.Read(p)
			if n > 0 || err != io.EOF {
				return n, err
			}
			c.reader = nil
		}
		_, msg, err := c.ws.ReadMessage()
		if err != nil {
			return 0, err
		}
		c.reader = bytes.NewReader(msg)
	}
}

func (c *WsNetConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ws.WriteMessage(websocket.BinaryMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *WsNetConn) Close() error {
	return c.ws.Close()
}

func (c *WsNetConn) LocalAddr() net.Addr  { return c.ws.LocalAddr() }
func (c *WsNetConn) RemoteAddr() net.Addr { return c.ws.RemoteAddr() }

func (c *WsNetConn) SetDeadline(t time.Time) error {
	if err := c.ws.SetReadDeadline(t); err != nil {
		return err
	}
	return c.ws.SetWriteDeadline(t)
}

func (c *WsNetConn) SetReadDeadline(t time.Time) error  { return c.ws.SetReadDeadline(t) }
func (c *WsNetConn) SetWriteDeadline(t time.Time) error { return c.ws.SetWriteDeadline(t) }
