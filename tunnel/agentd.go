package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog"
)

// ErrAgentdRejected means the platform refused the daemon's credential or
// registration. It ends the fast reconnect loop; the caller retries slowly.
var ErrAgentdRejected = errors.New("the platform refused this machine's pw code tunnel")

// ErrAgentdUnsupported means the platform predates daemon tunnels.
var ErrAgentdUnsupported = errors.New("the platform does not accept pw code tunnels from this machine yet")

type AgentdState string

const (
	AgentdConnecting   AgentdState = "connecting"
	AgentdConnected    AgentdState = "connected"
	AgentdReconnecting AgentdState = "reconnecting"
)

// AgentdEvent reports a tunnel state change; Err is set while reconnecting.
type AgentdEvent struct {
	State     AgentdState
	Transport string
	Err       error
}

// AgentdServeConfig describes a pw code daemon serving its own tunnel.
// HandleStream receives each pwcode stream after its status line, ready for HTTP.
type AgentdServeConfig struct {
	MachineID      string
	Hostname       string
	ClientVersion  string
	NetDialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	HandleStream   func(net.Conn)
	OnState        func(AgentdEvent)
	// Goodbye reports, as the tunnel is stopped, whether this computer is going away
	// rather than handing its tunnel on; the platform then forgets it at once instead
	// of keeping it for a reconnect.
	Goodbye func() bool
}

func (c AgentdServeConfig) validate() error {
	if !AgentdMachineIDPattern.MatchString(c.MachineID) {
		return fmt.Errorf("invalid machine id %q", c.MachineID)
	}
	if c.HandleStream == nil {
		return errors.New("agentd tunnel needs a stream handler")
	}
	return nil
}

func (c AgentdServeConfig) emit(ev AgentdEvent) {
	if c.OnState != nil {
		c.OnState(ev)
	}
}

func (c AgentdServeConfig) dialSpec(token string) DialSpec {
	values := url.Values{}
	values.Set("machineId", c.MachineID)
	if c.Hostname != "" {
		values.Set("hostname", c.Hostname)
	}
	if c.ClientVersion != "" {
		values.Set("agentVersion", c.ClientVersion)
	}
	values.Set("mux", TunnelMuxPortunus)
	return DialSpec{
		Label: "pw code tunnel",
		Hello: TunnelHello{
			Kind:          TunnelKindAgentd,
			Authorization: "Bearer " + token,
			MachineID:     c.MachineID,
			Hostname:      c.Hostname,
			AgentVersion:  c.ClientVersion,
		},
		WSPath:         AgentdTunnelPath,
		WSQuery:        values.Encode(),
		NetDial:        c.NetDialContext,
		Terminal:       ErrAgentdRejected,
		Unsupported:    ErrAgentdUnsupported,
		Refused:        []int{http.StatusBadRequest, http.StatusTooManyRequests},
		OffersPortunus: true,
	}
}

// TokenSource returns the credential for one dial; a renewing source keeps a
// tunnel that redials for hours on a current token.
type TokenSource func(ctx context.Context) (string, error)

// StaticToken is a TokenSource for a credential that does not change.
func StaticToken(token string) TokenSource {
	return func(context.Context) (string, error) { return token, nil }
}

// ServeAgentd keeps the daemon's tunnel connected until ctx is cancelled,
// reconnecting with capped backoff. It returns the platform's exit reason when
// told to stop (another connection took this machine over), ErrAgentdRejected
// or ErrAgentdUnsupported when the platform turns the registration away, and
// "" / nil on cancellation, and the token source's error when it has none to give.
func ServeAgentd(ctx context.Context, platformHost string, token TokenSource, cfg AgentdServeConfig, insecureTLS, quicEnabled bool) (string, error) {
	if err := cfg.validate(); err != nil {
		return "", err
	}
	quicAvail := NewQUICAvailability(quicEnabled)
	backoff := BackoffMin
	log := zerolog.Ctx(ctx)
	// downSince is when the connection last up dropped, and zero while one is up or none has been.
	var downSince time.Time
	onState := cfg.OnState
	cfg.OnState = func(ev AgentdEvent) {
		if ev.State == AgentdConnected && !downSince.IsZero() {
			log.Info().Str("transport", ev.Transport).Dur("down", time.Since(downSince)).Msg("piko tunnel reconnected")
			downSince = time.Time{}
		}
		if onState != nil {
			onState(ev)
		}
	}
	cfg.emit(AgentdEvent{State: AgentdConnecting})
	// dialNext dials the tunnel a move asks for, bounded so one that can't go through leaves the
	// connection it came on serving.
	dialNext := func(ctx context.Context) (*agentdConn, error) {
		ctx, cancel := context.WithTimeout(ctx, agentdMoveDial)
		defer cancel()
		current, err := token(ctx)
		if err != nil {
			return nil, err
		}
		return dialAgentd(ctx, platformHost, current, cfg, insecureTLS, &quicAvail)
	}
	var next *agentdConn
	for {
		conn := next
		next = nil
		var err error
		if conn == nil {
			current, tokenErr := token(ctx)
			if tokenErr != nil {
				if ctx.Err() != nil {
					//nolint:nilerr // Local cancellation is a clean shutdown.
					return "", nil
				}
				return "", tokenErr
			}
			conn, err = dialAgentd(ctx, platformHost, current, cfg, insecureTLS, &quicAvail)
		}
		var served time.Duration
		var reason string
		if err == nil {
			served, reason, next, err = serveAgentdOnce(ctx, conn, cfg, dialNext)
			if next != nil {
				log.Info().Str("transport", next.transport).Dur("connected_for", served).Msg("piko tunnel moved to another of the platform's servers")
				backoff = BackoffMin
				continue
			}
		}
		if reason != "" {
			if !agentdExitTransient(reason) {
				return reason, nil
			}
			err = fmt.Errorf("the platform closed the tunnel: %s", reason)
		}
		if ctx.Err() != nil {
			//nolint:nilerr // Local cancellation is a clean shutdown.
			return "", nil
		}
		if errors.Is(err, ErrAgentdRejected) || errors.Is(err, ErrAgentdUnsupported) {
			return "", err
		}
		// A tunnel the platform closes as soon as it is accepted, as when its registration fails,
		// backs off like a failed dial.
		if served >= agentdStableAfter {
			backoff = BackoffMin
		}
		if served == 0 {
			log.Debug().Err(err).Dur("retry_in", backoff).Msg("piko tunnel dial failed; retrying")
		} else {
			downSince = time.Now()
			log.Info().Err(err).Dur("connected_for", served).Dur("retry_in", backoff).Msg("piko tunnel dropped; reconnecting")
		}
		cfg.emit(AgentdEvent{State: AgentdReconnecting, Err: err})
		select {
		case <-ctx.Done():
			return "", nil
		case <-time.After(backoff):
		}
		backoff = NextBackoff(backoff)
	}
}

// agentdExitTransient is an exit that says nothing about who holds this machine:
// its lease expired or its heartbeat was missed, so standing down would strand it.
func agentdExitTransient(reason string) bool {
	return reason == TunnelExitReasonDeleted || reason == TunnelDisplaceReasonStaleHeartbeat
}

// agentdConn is a tunnel dialed and acknowledged, not yet served. control is nil until a websocket
// tunnel over yamux accepts the control stream the platform opens.
type agentdConn struct {
	session   Session
	control   net.Conn
	transport string
	ack       TunnelAckMessage
}

func dialAgentd(ctx context.Context, platformHost, token string, cfg AgentdServeConfig, insecureTLS bool, quicAvail *QUICAvailability) (*agentdConn, error) {
	session, control, transport, ack, err := Dial(ctx, platformHost, cfg.dialSpec(token), insecureTLS, quicAvail)
	if err != nil {
		return nil, err
	}
	return &agentdConn{session: session, control: control, transport: transport, ack: ack}, nil
}

// serveAgentdOnce serves one connection until it drops, and reports how long it served. Asked to
// move, it dials next and returns it while this one, which the platform lets go once next has taken
// over, finishes what it was asked first.
func serveAgentdOnce(ctx context.Context, conn *agentdConn, cfg AgentdServeConfig, dialNext func(context.Context) (*agentdConn, error)) (served time.Duration, reason string, next *agentdConn, err error) {
	session, ack := conn.session, conn.ack
	connClosed := make(chan struct{})
	defer func() {
		close(connClosed)
		if next != nil {
			go lingerMoved(ctx, session)
			return
		}
		session.Close()
	}()
	accepted := make(chan net.Conn, 1)
	go func() {
		select {
		case <-ctx.Done():
		case <-connClosed:
			return
		}
		select {
		case control := <-accepted:
			if ack.Supports(TunnelCapabilityGoodbye) && cfg.Goodbye != nil && cfg.Goodbye() {
				sayAgentdGoodbye(session, control)
			}
		default:
		}
		session.Close()
	}()

	controlStream := conn.control
	if controlStream == nil {
		controlStream, err = session.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return 0, "", nil, nil
			}
			return 0, "", nil, fmt.Errorf("accept control stream: %w", err)
		}
	}
	accepted <- controlStream
	reasonCh := make(chan string, 1)
	moveCh := make(chan struct{}, 1)
	controlDone := make(chan struct{})
	go func() {
		defer close(controlDone)
		ReadControlStream(controlStream, reasonCh, session, func() {
			select {
			case moveCh <- struct{}{}:
			default:
			}
		})
	}()
	cfg.emit(AgentdEvent{State: AgentdConnected, Transport: conn.transport})
	connectedAt := time.Now()
	ticks, stopTicks := agentdWakeTicks()
	defer stopTicks()
	slept := make(chan struct{})
	go func() {
		if wokeFromSleep(connectedAt, ticks, connClosed) {
			close(slept)
			session.Close()
		}
	}()
	// Streams are taken on their own, so a connection that moved keeps answering what the
	// platform already sent it.
	ended := make(chan error, 1)
	go func() {
		for {
			stream, err := session.Accept()
			if err != nil {
				ended <- err
				return
			}
			go handleAgentdStream(stream, cfg.HandleStream)
		}
	}()

	for {
		select {
		case <-moveCh:
			moved, err := dialNext(ctx)
			if err != nil {
				zerolog.Ctx(ctx).Info().Err(err).Msg("piko tunnel could not move; staying on this connection")
				continue
			}
			return time.Since(connectedAt), "", moved, nil
		case err := <-ended:
			served := time.Since(connectedAt)
			// A platform that closes right after its exit message can beat the
			// control reader here; the reader still drains what arrived first.
			select {
			case <-controlDone:
			case <-time.After(agentdControlDrain):
			}
			select {
			case r := <-reasonCh:
				return served, r, nil, nil
			default:
			}
			if ctx.Err() != nil {
				return served, "", nil, nil
			}
			select {
			case <-slept:
				return served, "", nil, errAgentdSlept
			default:
			}
			return served, "", nil, fmt.Errorf("pw code tunnel closed: %w", err)
		}
	}
}

// lingerMoved keeps a connection a move left answering what the platform started on it, until the
// platform lets it go once the next connection has taken over, or agentdMoveLinger has passed.
func lingerMoved(ctx context.Context, session Session) {
	select {
	case <-session.CloseChan():
	case <-ctx.Done():
	case <-time.After(agentdMoveLinger):
	}
	session.Close()
}

const (
	agentdConnectLineTimeout = 30 * time.Second
	agentdConnectLineMax     = 512
	agentdControlDrain       = time.Second
	agentdStableAfter        = 10 * time.Second
	agentdWakeCheck          = 5 * time.Second
	agentdSleepGap           = 10 * time.Second
	// agentdMoveDial bounds dialing the tunnel a move asks for.
	agentdMoveDial = 15 * time.Second
	// agentdMoveLinger bounds how long a connection a move left keeps answering; the platform lets it
	// go sooner, once its servers have drained.
	agentdMoveLinger = 30 * time.Second
)

var errAgentdSlept = errors.New("this computer was asleep")

// sayAgentdGoodbye tells the platform this computer is going away and waits, bounded,
// for it to close the tunnel once it has read that: closing first can lose the message.
func sayAgentdGoodbye(session Session, control net.Conn) {
	_ = control.SetWriteDeadline(time.Now().Add(FinalMessageLinger))
	if err := json.NewEncoder(control).Encode(TunnelGoodbyeMessage{Type: MessageTypeTunnelGoodbye}); err != nil {
		return
	}
	select {
	case <-session.CloseChan():
	case <-time.After(FinalMessageLinger):
	}
}

var agentdWakeTicks = func() (<-chan time.Time, func()) {
	ticker := time.NewTicker(agentdWakeCheck)
	return ticker.C, ticker.Stop
}

// wokeFromSleep reports whether a tick, one per agentdWakeCheck of monotonic time, found the wall clock
// agentdSleepGap further on. The monotonic clock stops while the machine sleeps, so on wake the tunnel's
// keepalive resumes its countdown and can take another minute to notice the platform dropped the link.
func wokeFromSleep(since time.Time, ticks <-chan time.Time, done <-chan struct{}) bool {
	last := since.Round(0)
	for {
		select {
		case <-done:
			return false
		case tick := <-ticks:
			tick = tick.Round(0)
			if tick.Sub(last)-agentdWakeCheck >= agentdSleepGap {
				return true
			}
			last = tick
		}
	}
}

// handleAgentdStream answers one platform stream. The tunnel reaches only this
// daemon, so the pwcode verb's account name is not consulted: the daemon is
// already the account it serves.
func handleAgentdStream(stream net.Conn, handle func(net.Conn)) {
	_ = stream.SetReadDeadline(time.Now().Add(agentdConnectLineTimeout))
	reader := bufio.NewReaderSize(stream, agentdConnectLineMax)
	raw, err := reader.ReadSlice('\n')
	if err != nil {
		stream.Close()
		return
	}
	_ = stream.SetReadDeadline(time.Time{})
	line := strings.TrimRight(string(raw), "\r\n")
	if !strings.HasPrefix(line, ConnectPWCodeHeader) {
		_, _ = io.WriteString(stream, "ERR "+StreamErrUnsupported+" this tunnel serves pw code only\n")
		stream.Close()
		return
	}
	if _, err := io.WriteString(stream, StreamStatusOK+"\n"); err != nil {
		stream.Close()
		return
	}
	handle(PrefetchedConn{Reader: reader, Conn: stream})
}
