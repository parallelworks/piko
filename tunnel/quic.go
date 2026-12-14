package tunnel

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"time"

	"github.com/quic-go/quic-go"
)

// TunnelALPN is the private ALPN token the QUIC tunnel negotiates. The ingress QUIC
// listener dispatches connections between the tunnel and HTTP/3 ("h3") by negotiated
// protocol on one UDP socket.
const TunnelALPN = "pw-tunnel/1"

const (
	TunnelKindEndpoint = "endpoint"
	TunnelKindAgent    = "agent"
	TunnelKindAgentd   = "agentd"
)

// AgentdTunnelPath is where a pw code daemon on a computer without a pw agent
// registers its own tunnel.
const AgentdTunnelPath = "/ws/agentd/tunnel"

// AgentdMachineIDPattern is the daemon's stable per-machine id; it never parses
// as an ObjectID, so it cannot collide with a resource id.
var AgentdMachineIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// QUICDialTimeout bounds the QUIC handshake attempt. A UDP-blackholing network gives
// no error, only silence, so the fallback to the websocket tunnel triggers on this
// timeout.
const QUICDialTimeout = 2 * time.Second

// ResolveShouldTryQUIC decides whether a tunnel should attempt QUIC first. The
// PW_TUNNEL_QUIC override wins when set — "1" forces QUIC on, "0" forces it off — so
// an operator can override discovery; otherwise the platform's advertised capability
// (from /api/settings) decides, so clients only pay the websocket-fallback cost where
// QUIC is actually offered.
func ResolveShouldTryQUIC(override string, advertised bool) bool {
	switch override {
	case "1":
		return true
	case "0":
		return false
	default:
		return advertised
	}
}

// QUICRetryCooldown is how long a broken-QUIC verdict suppresses further QUIC dial
// attempts, so a blocked path pays the dial timeout once per window, not on every
// reconnect.
const QUICRetryCooldown = 5 * time.Minute

// FinalMessageLinger bounds how long a final control message (ack/exit) is given to
// reach the peer before the QUIC connection is torn down. CloseWithError discards
// unflushed stream data, so the sender must wait for the peer to read.
const FinalMessageLinger = 3 * time.Second

// QUICAvailability caches a broken-QUIC verdict for one tunnel's reconnect loop. It has no
// internal locking: each tunnel owns one instance accessed only from its single reconnect
// goroutine (the endpoint dialer keeps it goroutine-local; the agent guards it with the
// TunnelClient mutex). It is not safe for concurrent use. enabled is the resolved
// discovery/override decision (see ResolveShouldTryQUIC); a zero-value availability never
// attempts QUIC.
type QUICAvailability struct {
	enabled  bool
	brokenAt time.Time
}

// NewQUICAvailability returns an availability gate that attempts QUIC only when enabled.
func NewQUICAvailability(enabled bool) QUICAvailability {
	return QUICAvailability{enabled: enabled}
}

func (a *QUICAvailability) Usable() bool {
	return a.enabled && (a.brokenAt.IsZero() || time.Since(a.brokenAt) >= QUICRetryCooldown)
}

func (a *QUICAvailability) MarkBroken() { a.brokenAt = time.Now() }

// helloExchangeTimeout bounds the hello/ack exchange on an established connection,
// mirroring waitForAck's 10s websocket read deadline.
const helloExchangeTimeout = 10 * time.Second

// tunnelHelloMaxBytes caps the pre-auth hello/ack line so an unauthenticated peer
// can't stream unbounded JSON.
const tunnelHelloMaxBytes = 64 * 1024

// TunnelHello is the first message on the first client-opened QUIC stream, carrying
// what the websocket transport sends via the Authorization header and query string.
// The hello stream then stays open as the tunnel's control stream: QUIC streams are
// invisible to the peer until their first write, so a server-opened, initially-silent
// control stream would never surface in Accept. Reusing the hello stream means every
// stream in the protocol writes on open.
type TunnelHello struct {
	Kind          string    `json:"kind"` // TunnelKindEndpoint or TunnelKindAgent
	Authorization string    `json:"authorization"`
	Port          int       `json:"port,omitempty"`
	SocketPath    string    `json:"socketPath,omitempty"`
	KeepAlive     bool      `json:"keepAlive,omitempty"`
	ClusterName   string    `json:"clusterName,omitempty"`
	AgentVersion  string    `json:"agentVersion,omitempty"`
	Capabilities  []string  `json:"capabilities"`
	MachineID     string    `json:"machineId,omitempty"`
	Hostname      string    `json:"hostname,omitempty"`
	HostKeys      *HostKeys `json:"hostKeys,omitempty"`
	Logs          bool      `json:"logs,omitempty"`
}

// HostKeys holds the SSH host keys an agent reports in its hello,
// grouped by server.
type HostKeys struct {
	PwServer []string `json:"pwServer,omitempty"`
	Sshd     []string `json:"sshd,omitempty"`
}

// TunnelQUICConfig is the tunnel dialer's config, mirroring the websocket transport's
// liveness characteristics: dead peers detected within ~60s, and stream concurrency well
// above what tunneled request bursts need. The client-side keepalive pings elicit ACKs,
// keeping both peers' idle timeouts from firing while the path is healthy.
func TunnelQUICConfig() *quic.Config {
	return &quic.Config{
		MaxIdleTimeout:     60 * time.Second,
		KeepAlivePeriod:    25 * time.Second,
		MaxIncomingStreams: 1024,
	}
}

func WriteTunnelHello(w io.Writer, hello TunnelHello) error {
	return json.NewEncoder(w).Encode(hello)
}

func ReadTunnelHello(br *bufio.Reader) (TunnelHello, error) {
	var hello TunnelHello
	err := readBoundedJSONLine(br, &hello)
	return hello, err
}

func ReadTunnelAck(br *bufio.Reader) (TunnelAckMessage, error) {
	var ack TunnelAckMessage
	err := readBoundedJSONLine(br, &ack)
	return ack, err
}

// readBoundedJSONLine reads one newline-terminated JSON message, failing once it
// exceeds tunnelHelloMaxBytes instead of buffering unboundedly. A complete message whose
// stream ends without the trailing newline (peer wrote then half-closed) is still parsed,
// so the wire format doesn't depend on the sender flushing a newline before FIN.
func readBoundedJSONLine(br *bufio.Reader, v any) error {
	var line []byte
	for {
		frag, err := br.ReadSlice('\n')
		line = append(line, frag...)
		if err == nil {
			return json.Unmarshal(line, v)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			// Stream ended (e.g. EOF): parse what arrived if it's a whole message,
			// otherwise surface the read error.
			if len(line) > 0 {
				if uerr := json.Unmarshal(line, v); uerr == nil {
					return nil
				}
			}
			return err
		}
		if len(line) > tunnelHelloMaxBytes {
			return errors.New("tunnel hello message too long")
		}
	}
}

// DialQUICTunnel dials the platform's QUIC listener and performs the hello/ack
// exchange. On success the caller owns the session and must inspect the ack; the
// returned conn is the hello stream, now the tunnel's control stream, with any bytes
// buffered past the ack preserved. On error everything is already closed.
func DialQUICTunnel(ctx context.Context, platformHost string, hello TunnelHello, insecureTLS bool) (Session, net.Conn, TunnelAckMessage, error) {
	tlsConf := &tls.Config{
		NextProtos: []string{TunnelALPN},
		MinVersion: tls.VersionTLS13,
	}
	if insecureTLS {
		tlsConf.InsecureSkipVerify = true //nolint:gosec // local-dev opt-in, mirrors the websocket tunnel
	}

	// platformHost is a bare hostname; QUIC needs an explicit UDP host:port.
	addr := platformHost
	if _, _, err := net.SplitHostPort(platformHost); err != nil {
		addr = net.JoinHostPort(platformHost, "443")
	}

	dialCtx, cancel := context.WithTimeout(ctx, QUICDialTimeout)
	defer cancel()
	conn, err := quic.DialAddr(dialCtx, addr, tlsConf, TunnelQUICConfig())
	if err != nil {
		return nil, nil, TunnelAckMessage{}, fmt.Errorf("quic dial: %w", err)
	}
	sess := WrapQUIC(conn)

	control, ack, err := clientHelloExchange(sess, hello)
	if err != nil {
		sess.Close()
		return nil, nil, TunnelAckMessage{}, err
	}
	return sess, control, ack, nil
}

func clientHelloExchange(sess Session, hello TunnelHello) (net.Conn, TunnelAckMessage, error) {
	stream, err := sess.Open()
	if err != nil {
		return nil, TunnelAckMessage{}, fmt.Errorf("open hello stream: %w", err)
	}
	_ = stream.SetDeadline(time.Now().Add(helloExchangeTimeout))
	if err := WriteTunnelHello(stream, hello); err != nil {
		stream.Close()
		return nil, TunnelAckMessage{}, fmt.Errorf("send tunnel hello: %w", err)
	}
	br := bufio.NewReader(stream)
	ack, err := ReadTunnelAck(br)
	if err != nil {
		stream.Close()
		return nil, TunnelAckMessage{}, fmt.Errorf("read tunnel ack: %w", err)
	}
	_ = stream.SetDeadline(time.Time{})
	return PrefetchedConn{Reader: br, Conn: stream}, ack, nil
}

// AcceptTunnelHello reads the hello from a QUIC connection's first client-opened
// stream and returns it with the stream (the tunnel's control stream from here on),
// preserving any buffered bytes. The caller answers with a TunnelAckMessage.
func AcceptTunnelHello(ctx context.Context, conn *quic.Conn) (TunnelHello, net.Conn, error) {
	acceptCtx, cancel := context.WithTimeout(ctx, helloExchangeTimeout)
	defer cancel()
	stream, err := conn.AcceptStream(acceptCtx)
	if err != nil {
		return TunnelHello{}, nil, fmt.Errorf("accept hello stream: %w", err)
	}
	sconn := &quicStreamConn{Stream: stream, conn: conn}
	_ = sconn.SetReadDeadline(time.Now().Add(helloExchangeTimeout))
	br := bufio.NewReader(sconn)
	hello, err := ReadTunnelHello(br)
	if err != nil {
		sconn.Close()
		return TunnelHello{}, nil, fmt.Errorf("read tunnel hello: %w", err)
	}
	_ = sconn.SetReadDeadline(time.Time{})
	return hello, PrefetchedConn{Reader: br, Conn: sconn}, nil
}
