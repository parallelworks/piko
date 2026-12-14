package tunnel

import (
	"context"
	"encoding/json"
	"net"
	"time"

	"github.com/giraffesyo/portunus"
)

// A daemon offers portunus with this mux query value on its websocket tunnel, and a platform that
// takes it answers with the capability. Either side without it keeps yamux.
const (
	TunnelMuxPortunus        = "portunus"
	TunnelCapabilityPortunus = "portunus"
)

// MessageTypeTunnelControl opens a portunus tunnel's control stream: a portunus stream reaches its
// peer only with its first frame, and streams are announced in no set order, so the daemon opens
// the control stream itself and says what it is.
const MessageTypeTunnelControl = "tunnel-control"

// portunusConfig keeps yamux's per-stream window, so a pod holds no more of a stream than it did,
// and reads through a buffer the websocket's size: the carrier already holds each whole message,
// and a pod holds one session per connected computer. A test scales its keepalive.
var portunusConfig = func() *portunus.Config {
	return &portunus.Config{MaxWindow: MaxStreamWindow, ReadBufferSize: WSBufferSize}
}

// PortunusClient is the platform's end of a tunnel carried over portunus. Its liveness rests on
// what arrives rather than on a ping's round trip, so a link busy carrying a large reply, whose
// answers to pings wait behind it, is not taken for a dead one, as yamux takes it.
func PortunusClient(ctx context.Context, conn net.Conn) (Session, error) {
	sess, err := portunus.Client(conn, portunusConfig())
	if err != nil {
		return nil, err
	}
	return wrapPortunus(ctx, sess), nil
}

// openPortunusTunnel is the daemon's end of a tunnel carried over portunus, with its control stream.
func openPortunusTunnel(ctx context.Context, conn net.Conn) (Session, net.Conn, error) {
	sess, err := portunus.Server(conn, portunusConfig())
	if err != nil {
		return nil, nil, err
	}
	session := wrapPortunus(ctx, sess)
	control, err := session.Open()
	if err != nil {
		session.Close()
		return nil, nil, err
	}
	if err := json.NewEncoder(control).Encode(struct {
		Type string `json:"type"`
	}{MessageTypeTunnelControl}); err != nil {
		session.Close()
		return nil, nil, err
	}
	return session, control, nil
}

// Like yamux's, Accept returns only once the session closes, never when ctx is cancelled: a daemon
// that is stopping says goodbye over the session and then closes it itself.
type portunusSession struct {
	ctx  context.Context
	sess *portunus.NativeSession
	done chan struct{}
}

var _ Session = (*portunusSession)(nil)

func wrapPortunus(ctx context.Context, sess *portunus.NativeSession) *portunusSession {
	s := &portunusSession{ctx: context.WithoutCancel(ctx), sess: sess, done: make(chan struct{})}
	go func() {
		_ = sess.Wait()
		close(s.done)
	}()
	return s
}

func (s *portunusSession) Open() (net.Conn, error) {
	return s.sess.OpenStream(s.ctx)
}

func (s *portunusSession) Accept() (net.Conn, error) {
	return s.sess.AcceptStream(s.ctx)
}

func (s *portunusSession) Close() error { return s.sess.Close() }

func (s *portunusSession) IsClosed() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *portunusSession) CloseChan() <-chan struct{} { return s.done }

// Ping reports the session's state without a round trip, which portunus's own keepalive makes.
func (s *portunusSession) Ping() (time.Duration, error) {
	if s.IsClosed() {
		return 0, s.sess.Wait()
	}
	return 0, nil
}
