package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/giraffesyo/portunus"
)

// A client offers portunus with this mux query value on its websocket tunnel, and a platform that
// takes it answers with the capability. Either side without it keeps yamux.
const (
	TunnelMuxPortunus        = "portunus"
	TunnelCapabilityPortunus = "portunus"
)

// MessageTypeTunnelControl opens a portunus tunnel's control stream: a portunus stream reaches its
// peer only with its first frame, and streams are announced in no set order, so the client opens
// the control stream itself and says what it is.
const MessageTypeTunnelControl = "tunnel-control"

// portunusConfig keeps yamux's per-stream window, so a pod holds no more of a stream than it did,
// and reads through a buffer the websocket's size: the carrier already holds each whole message,
// and a pod holds one session per connected computer. It takes as many streams at once as a busy
// cluster's sessions open, where yamux set no limit, and keeps as many waiting as yamux did. A test
// scales its keepalive.
var portunusConfig = func() *portunus.Config {
	return &portunus.Config{
		MaxWindow:          MaxStreamWindow,
		ReadBufferSize:     WSBufferSize,
		MaxIncomingStreams: 16 << 10,
		AcceptBacklog:      256,
	}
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

// OpenPortunusTunnel is a client's end of a tunnel carried over portunus, with the control stream
// it opens.
func OpenPortunusTunnel(ctx context.Context, conn net.Conn) (Session, net.Conn, error) {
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

// maxControlHello bounds the control stream's first line, which is a short JSON object.
const maxControlHello = 256

var errNotControlStream = errors.New("the tunnel's first stream is not its control stream")

// ReadControlHello reads the line a client opens a portunus tunnel's control stream with, a byte at
// a time so nothing after it is taken from whoever reads the stream next.
func ReadControlHello(control net.Conn) error {
	line := make([]byte, 0, 64)
	var b [1]byte
	for len(line) < maxControlHello {
		if _, err := control.Read(b[:]); err != nil {
			return fmt.Errorf("reading the control stream's hello: %w", err)
		}
		if b[0] == '\n' {
			if ControlMessageType(line) != MessageTypeTunnelControl {
				return errNotControlStream
			}
			return nil
		}
		line = append(line, b[0])
	}
	return errNotControlStream
}

// Like yamux's, Accept returns only once the session closes, never when ctx is cancelled: a client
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
	st, err := s.sess.OpenStream(s.ctx)
	if err != nil {
		return nil, err
	}
	return &halfClosingStream{Stream: st}, nil
}

func (s *portunusSession) Accept() (net.Conn, error) {
	st, err := s.sess.AcceptStream(s.ctx)
	if err != nil {
		return nil, err
	}
	return &halfClosingStream{Stream: st}, nil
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

// streamCloseTimeout is yamux's StreamCloseTimeout: how long a stream closed here waits for its peer
// to close it too before it is let go.
const streamCloseTimeout = 5 * time.Minute

// maxReadAhead bounds what a stream closed here reads ahead of its reader while it waits for its
// peer's end; past it, the stream waits for a reader or streamCloseTimeout.
const maxReadAhead = 256 << 10

// halfClosingStream gives a portunus stream yamux's Close, which the tunnels' code was written
// against: it only ends this side's writing, as CloseWrite does, and the reply can still be read.
// Like yamux's, a stream closed here is let go once its peer has finished too, or for good after
// streamCloseTimeout, as yamux resets it.
type halfClosingStream struct {
	portunus.Stream

	writesClosed atomic.Bool

	mu sync.Mutex
	// reading counts callers' reads of the portunus stream itself. Once the stream is closed here
	// and the last returns, awaitPeerEnd takes its reading over for good, and Read serves what it
	// reads.
	reading      int
	takenOver    bool
	readingAhead bool
	ahead        []byte
	readEnd      error     // what ended the portunus stream's reading: io.EOF, a reset
	readDeadline time.Time // the caller's, which Read keeps itself once awaitPeerEnd takes over
	changed      chan struct{}
	halfClosed   bool
	released     bool
	linger       *time.Timer

	closing sync.Once
	closed  error
}

func (s *halfClosingStream) Write(p []byte) (int, error) {
	if s.writesClosed.Load() {
		return 0, portunus.ErrStreamClosed
	}
	return s.Stream.Write(p)
}

func (s *halfClosingStream) Read(p []byte) (int, error) {
	if !s.startRead() {
		return s.readAhead(p)
	}
	n, err := s.Stream.Read(p)
	s.endRead(err)
	return n, err
}

// WriteTo hands io.Copy the portunus stream's own, which the wrapper would hide. There is no
// ReadFrom: what io.Copy writes goes through Write, where Close can find it.
func (s *halfClosingStream) WriteTo(w io.Writer) (int64, error) {
	if !s.startRead() {
		return io.Copy(w, struct{ io.Reader }{s})
	}
	dst := &failedWriter{Writer: w}
	n, err := io.Copy(dst, s.Stream)
	switch {
	case err == nil:
		s.endRead(io.EOF)
	case dst.err != nil:
		s.endRead(nil)
	default:
		s.endRead(err)
	}
	return n, err
}

// failedWriter keeps what its writer failed with, which WriteTo's error does not tell from a read's.
type failedWriter struct {
	io.Writer
	err error
}

func (w *failedWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if err != nil {
		w.err = err
	}
	return n, err
}

func (s *halfClosingStream) SetReadDeadline(t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readDeadline = t
	s.broadcastLocked()
	if s.takenOver {
		return nil
	}
	return s.Stream.SetReadDeadline(t)
}

func (s *halfClosingStream) SetDeadline(t time.Time) error {
	if err := s.SetReadDeadline(t); err != nil {
		return err
	}
	return s.Stream.SetWriteDeadline(t)
}

// startRead counts a caller's read of the portunus stream itself, unless it is closed here.
func (s *halfClosingStream) startRead() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.halfClosed {
		return false
	}
	s.reading++
	return true
}

func (s *halfClosingStream) endRead(err error) {
	s.mu.Lock()
	s.reading--
	s.noteEndLocked(err)
	release := s.settleLocked()
	s.mu.Unlock()
	if release {
		_ = s.Stream.Close()
	}
}

// noteEndLocked keeps what ended the portunus stream's reading: anything but a passed deadline.
func (s *halfClosingStream) noteEndLocked(err error) {
	if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) && s.readEnd == nil {
		s.readEnd = err
		s.broadcastLocked()
	}
}

func (s *halfClosingStream) broadcastLocked() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

// settleLocked reports a stream closed here whose reading has ended, to be let go, as yamux lets a
// stream go on its peer's end or reset. Until then, with no caller reading the stream itself, it
// has awaitPeerEnd read on.
func (s *halfClosingStream) settleLocked() (release bool) {
	if !s.halfClosed || s.reading > 0 || s.released {
		return false
	}
	if s.readEnd != nil {
		s.released = true
		s.linger.Stop()
		return true
	}
	if !s.readingAhead && len(s.ahead) < maxReadAhead {
		if !s.takenOver {
			s.takenOver = true
			_ = s.Stream.SetReadDeadline(time.Time{})
		}
		s.readingAhead = true
		go s.awaitPeerEnd(maxReadAhead - len(s.ahead))
	}
	return false
}

func (s *halfClosingStream) Close() error {
	s.closing.Do(func() {
		s.writesClosed.Store(true)
		// Wakes a Write waiting for credit, which yamux's Close ends, so CloseWrite doesn't wait behind
		// it; a reset would also have the peer drop what it received but hasn't read.
		_ = s.Stream.SetWriteDeadline(time.Now())
		s.mu.Lock()
		s.halfClosed = true
		s.linger = time.AfterFunc(streamCloseTimeout, func() { _ = s.Stream.Close() })
		release := s.settleLocked()
		s.mu.Unlock()
		if release {
			s.closed = s.Stream.Close()
		} else {
			s.closed = s.Stream.CloseWrite()
		}
	})
	return s.closed
}

// awaitPeerEnd reads a stream closed here on toward its peer's end, as yamux lets such a stream go
// when the peer's end arrives, where portunus waits for a read to reach it, and holds a stream the
// peer opened until it is closed in full. What it reads is kept for Read.
func (s *halfClosingStream) awaitPeerEnd(room int) {
	b := make([]byte, 16<<10)
	for {
		n, err := s.Stream.Read(b[:min(len(b), room)])
		s.mu.Lock()
		if n > 0 {
			s.ahead = append(s.ahead, b[:n]...)
			s.broadcastLocked()
		}
		s.noteEndLocked(err)
		room = maxReadAhead - len(s.ahead)
		more := err == nil && room > 0
		if !more {
			s.readingAhead = false
		}
		release := s.settleLocked()
		s.mu.Unlock()
		if release {
			_ = s.Stream.Close()
		}
		if !more {
			return
		}
	}
}

// readAhead serves a read of a stream closed here from what awaitPeerEnd has read, by the caller's
// read deadline.
func (s *halfClosingStream) readAhead(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	for {
		if !s.readDeadline.IsZero() && !time.Now().Before(s.readDeadline) {
			s.mu.Unlock()
			return 0, os.ErrDeadlineExceeded
		}
		if len(s.ahead) > 0 {
			n := copy(p, s.ahead)
			s.ahead = s.ahead[n:]
			release := s.settleLocked()
			s.mu.Unlock()
			if release {
				_ = s.Stream.Close()
			}
			return n, nil
		}
		if s.readEnd != nil {
			err := s.readEnd
			s.mu.Unlock()
			return 0, err
		}
		if s.changed == nil {
			s.changed = make(chan struct{})
		}
		changed, deadline := s.changed, s.readDeadline
		s.mu.Unlock()
		awaitChange(changed, deadline)
		s.mu.Lock()
	}
}

func awaitChange(changed <-chan struct{}, deadline time.Time) {
	if deadline.IsZero() {
		<-changed
		return
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-changed:
	case <-timer.C:
	}
}
