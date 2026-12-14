package tunnel

import (
	"net"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/quic-go/quic-go"
)

// Session is the transport-agnostic multiplexed tunnel session both tunnel ends
// consume. *yamux.Session (the websocket transport) satisfies it natively; WrapQUIC
// adapts a QUIC connection to it.
type Session interface {
	Open() (net.Conn, error)
	Accept() (net.Conn, error)
	Close() error
	IsClosed() bool
	CloseChan() <-chan struct{}
	Ping() (time.Duration, error)
}

var _ Session = (*yamux.Session)(nil)

// WrapQUIC adapts a QUIC connection to Session with one native QUIC stream per tunnel
// stream, so streams get independent loss recovery instead of sharing one TCP flow's
// head-of-line blocking.
func WrapQUIC(conn *quic.Conn) Session { return &quicSession{conn: conn} }

type quicSession struct{ conn *quic.Conn }

func (s *quicSession) Open() (net.Conn, error) {
	stream, err := s.conn.OpenStreamSync(s.conn.Context())
	if err != nil {
		return nil, err
	}
	return &quicStreamConn{Stream: stream, conn: s.conn}, nil
}

func (s *quicSession) Accept() (net.Conn, error) {
	stream, err := s.conn.AcceptStream(s.conn.Context())
	if err != nil {
		return nil, err
	}
	return &quicStreamConn{Stream: stream, conn: s.conn}, nil
}

// Close signals the connection closed without waiting: quic-go's CloseWithError blocks
// until the run loop drains (it awaits conn.Context().Done()), and the registry closes
// displaced sessions while holding its write mutex, where a blocking teardown would stall
// every tunnel lookup on the pod. The run loop still emits CONNECTION_CLOSE from the
// goroutine. Callers that must deliver a final control message first use
// CloseAfterFinalMessage, which drains the peer before this fires.
func (s *quicSession) Close() error {
	go func() { _ = s.conn.CloseWithError(0, "") }()
	return nil
}

func (s *quicSession) IsClosed() bool { return s.conn.Context().Err() != nil }

func (s *quicSession) CloseChan() <-chan struct{} { return s.conn.Context().Done() }

// Ping reports connection state without a round-trip: QUIC has no application-level
// ping, so dead-peer detection is delegated to the client's keep-alive and
// MaxIdleTimeout (TunnelQUICConfig), which close the connection within the idle window.
func (s *quicSession) Ping() (time.Duration, error) { return 0, s.conn.Context().Err() }

// quicStreamConn presents a QUIC stream as a net.Conn. Stream.Close only sends FIN —
// exactly the CloseWrite half-close a relay needs — so Close additionally cancels the
// read side for a full teardown. Addresses come from the parent connection.
type quicStreamConn struct {
	*quic.Stream
	conn *quic.Conn
}

var _ net.Conn = (*quicStreamConn)(nil)

func (c *quicStreamConn) CloseWrite() error { return c.Stream.Close() }

func (c *quicStreamConn) Close() error {
	c.Stream.CancelRead(0)
	return c.Stream.Close()
}

func (c *quicStreamConn) LocalAddr() net.Addr  { return c.conn.LocalAddr() }
func (c *quicStreamConn) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }
