package tunnel

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"
	"github.com/rs/zerolog"
)

// Transport names reported through OnTransport and the Connected event.
const (
	TransportQUIC              = "quic"
	TransportWebsocket         = "websocket"
	TransportWebsocketPortunus = "websocket+portunus"
)

const (
	BackoffMin = 500 * time.Millisecond
	backoffMax = 10 * time.Second
)

func NextBackoff(d time.Duration) time.Duration {
	return min(d*2, backoffMax)
}

// DialSpec is what one kind of client-initiated tunnel sends to register.
// Hello carries the credential; the websocket transport sends it as the
// Authorization header. Terminal wraps rejections the client must not retry.
type DialSpec struct {
	Label    string
	Hello    TunnelHello
	WSPath   string
	WSQuery  string
	NetDial  func(ctx context.Context, network, addr string) (net.Conn, error)
	Terminal error
	// Unsupported, when set, is returned for a platform that predates the route:
	// a 404, the web app's page answering in place of an upgrade, or a QUIC
	// listener that does not know the tunnel kind.
	Unsupported error
	// Refused lists statuses, beyond 401 and 403, that turn the client away like
	// a rejected credential; the platform's own message is kept for the reason.
	Refused []int
	// OffersPortunus carries the websocket tunnel over portunus when the platform's ack takes the
	// mux the query offers.
	OffersPortunus bool
}

// Dial establishes one client-initiated tunnel connection, trying QUIC first when
// opted in and falling back to the websocket transport. A non-nil control conn means the
// transport already established the control stream (QUIC's hello stream); nil means the
// caller accepts it as the first inbound stream (websocket).
func Dial(ctx context.Context, platformHost string, spec DialSpec, insecureTLS bool, quicAvail *QUICAvailability) (Session, net.Conn, string, TunnelAckMessage, error) {
	log := zerolog.Ctx(ctx)
	if quicAvail.Usable() {
		session, control, ack, err := DialQUICTunnel(ctx, platformHost, spec.Hello, insecureTLS)
		if err == nil {
			if ack.Success {
				log.Info().Str("tunnel", spec.Label).Msg("Tunnel using QUIC transport")
				return session, control, TransportQUIC, ack, nil
			}
			// The ack arrived, so the QUIC path works; the rejection is auth-level.
			session.Close()
			if ack.Exit && ack.Error == TunnelRejectUnknownKind && spec.Unsupported != nil {
				return nil, nil, "", ack, spec.Unsupported
			}
			if ack.Exit {
				return nil, nil, "", ack, fmt.Errorf("%w: %s", spec.Terminal, ack.Error)
			}
			return nil, nil, "", ack, fmt.Errorf("%s rejected: %s", spec.Label, ack.Error)
		}
		if ctx.Err() != nil {
			return nil, nil, "", TunnelAckMessage{}, err
		}
		quicAvail.MarkBroken()
		log.Warn().Err(err).Dur("cooldown", QUICRetryCooldown).Msg("QUIC tunnel unavailable; falling back to websocket")
	}

	wsURL := "wss://" + platformHost + spec.WSPath + "?" + spec.WSQuery

	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		ReadBufferSize:   WSBufferSize,
		WriteBufferSize:  WSBufferSize,
		NetDialContext:   spec.NetDial,
	}
	// As the CLI's HTTP client does: platform proxy dialers ignore the target, so
	// an HTTP proxy only applies without one.
	if spec.NetDial == nil {
		dialer.Proxy = http.ProxyFromEnvironment
	}
	if insecureTLS {
		dialer.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // local-dev opt-in, mirrors agent tunnel
	}
	headers := http.Header{}
	headers.Set("Authorization", spec.Hello.Authorization)

	conn, resp, err := dialer.DialContext(ctx, wsURL, headers)
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
		}
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return nil, nil, "", TunnelAckMessage{}, fmt.Errorf("%w: status %d", spec.Terminal, resp.StatusCode)
		}
		// A platform without the route serves its web app there instead, with a 200.
		if resp != nil && slices.Contains(spec.Refused, resp.StatusCode) {
			return nil, nil, "", TunnelAckMessage{}, fmt.Errorf("%w: %s", spec.Terminal, refusalMessage(resp))
		}
		if resp != nil && spec.Unsupported != nil && (resp.StatusCode == http.StatusNotFound || resp.StatusCode/100 == 2) {
			return nil, nil, "", TunnelAckMessage{}, spec.Unsupported
		}
		if resp != nil {
			return nil, nil, "", TunnelAckMessage{}, fmt.Errorf("%s dial failed (status %d): %w", spec.Label, resp.StatusCode, err)
		}
		return nil, nil, "", TunnelAckMessage{}, fmt.Errorf("%s dial failed: %w", spec.Label, err)
	}

	CapUnsent(conn.UnderlyingConn())

	ack, err := waitForAck(conn, spec.Label)
	if err != nil {
		conn.Close()
		if ack.Exit {
			return nil, nil, "", ack, fmt.Errorf("%w: %s", spec.Terminal, ack.Error)
		}
		return nil, nil, "", ack, err
	}

	netConn := NewWsNetConn(conn)
	if spec.OffersPortunus && ack.Supports(TunnelCapabilityPortunus) {
		session, control, err := openPortunusTunnel(ctx, netConn)
		if err != nil {
			conn.Close()
			return nil, nil, "", ack, fmt.Errorf("establishing %s: %w", spec.Label, err)
		}
		return session, control, TransportWebsocketPortunus, ack, nil
	}
	session, err := yamux.Server(netConn, TunnelYamuxConfig())
	if err != nil {
		conn.Close()
		return nil, nil, "", ack, fmt.Errorf("establishing %s: %w", spec.Label, err)
	}
	return session, nil, TransportWebsocket, ack, nil
}

// ReadControlStream decodes platform->CLI control messages; a tunnel-exit reports its reason
// and closes the session so the serving loop returns it. moved, when set, is called for each ask to move.
func ReadControlStream(stream net.Conn, reasonCh chan<- string, session Session, moved func()) {
	defer stream.Close()
	decoder := json.NewDecoder(stream)
	for {
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return
		}
		switch ControlMessageType(raw) {
		case MessageTypeTunnelExit:
			var exit TunnelExitCommand
			_ = json.Unmarshal(raw, &exit)
			reasonCh <- exit.Reason
			session.Close()
			return
		case MessageTypeTunnelMove:
			if moved != nil {
				moved()
			}
		}
	}
}

func waitForAck(conn *websocket.Conn, label string) (TunnelAckMessage, error) {
	var ack TunnelAckMessage
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return ack, err
	}
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()

	msgType, msg, err := conn.ReadMessage()
	if err != nil {
		return ack, err
	}
	if msgType != websocket.BinaryMessage || len(msg) < 1 || msg[0] != MessageTypeTunnelAck {
		return ack, fmt.Errorf("invalid %s ack", label)
	}
	if err := json.Unmarshal(msg[1:], &ack); err != nil {
		return ack, err
	}
	if !ack.Success {
		return ack, fmt.Errorf("%s rejected: %s", label, ack.Error)
	}
	return ack, nil
}

// refusalMessage is the platform's own explanation from an error body, falling
// back to the status code.
func refusalMessage(resp *http.Response) string {
	var body struct {
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body) == nil {
		if body.Detail != "" {
			return body.Detail
		}
		if body.Message != "" {
			return body.Message
		}
	}
	return fmt.Sprintf("status %d", resp.StatusCode)
}
