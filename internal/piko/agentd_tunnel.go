package piko

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/tunnel"
)

// agentdEvaluateInterval paces the check of whether anything here is still
// shared; the hooks that change it nudge the tunnel sooner.
const agentdEvaluateInterval = 30 * time.Second

// agentdRetryDelay spaces redials after a run the platform ended or refused, and
// doubles for each refusal in a row of the same credential up to
// agentdMaxRetryDelay, so a revoked one settles at a slow retry while a platform
// blip clears on the first.
var (
	agentdRetryDelay    = agentdEvaluateInterval
	agentdMaxRetryDelay = 10 * time.Minute
)

func agentdBackoff(failures int) time.Duration {
	delay := agentdRetryDelay
	for range failures - 1 {
		if delay >= agentdMaxRetryDelay {
			break
		}
		delay *= 2
	}
	return min(delay, agentdMaxRetryDelay)
}

var errAgentdTunnelPanicked = errors.New("the platform tunnel stopped unexpectedly")

// agentdTunnel is the daemon's own link to the platform, so a computer with no
// pw agent can be driven from the web app. It is up only while something here
// is open to remote drive.
type agentdTunnel struct {
	server  *appServer
	streams *streamListener
	nudges  chan struct{}
	// explicit marks a pending nudge as the owner acting: an explicit /rc or
	// settings change retries a connection the platform turned away.
	explicit atomic.Bool

	mu     sync.Mutex
	status serverapi.RemoteTunnel
}

// agentdLink is where the tunnel dials and with what. key names the credential:
// a `pw auth login` context keeps its key across renewals and gets a new one
// when signed in again.
type agentdLink struct {
	host  string
	key   string
	token tunnel.TokenSource
}

type agentdRun struct {
	key       string
	cancel    context.CancelFunc
	connected atomic.Bool
}

type agentdRunEnd struct {
	run    *agentdRun
	reason string
	err    error
}

func newAgentdTunnel(s *appServer) *agentdTunnel {
	return &agentdTunnel{
		server:  s,
		streams: newStreamListener(),
		nudges:  make(chan struct{}, 1),
		status:  serverapi.RemoteTunnel{State: serverapi.RemoteTunnelOff},
	}
}

func (t *agentdTunnel) nudge(explicit bool) {
	if t == nil {
		return
	}
	if explicit {
		t.explicit.Store(true)
	}
	select {
	case t.nudges <- struct{}{}:
	default:
	}
}

func (t *agentdTunnel) snapshot() *serverapi.RemoteTunnel {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	status := t.status
	return &status
}

func (t *agentdTunnel) setStatus(state, detail string) {
	t.mu.Lock()
	changed := t.status.State != state || t.status.Detail != detail
	t.status = serverapi.RemoteTunnel{State: state, Detail: detail}
	t.mu.Unlock()
	if changed {
		t.server.emitStateAll()
	}
}

// run owns the tunnel until ctx ends: one connection at a time, restarted when
// the signed-in identity changes, and held down after another connection took
// the machine over until the owner acts or the identity changes.
func (t *agentdTunnel) run(ctx context.Context) {
	ticker := time.NewTicker(agentdEvaluateInterval)
	defer ticker.Stop()
	ended := make(chan agentdRunEnd, 1)
	var cur *agentdRun
	var halted string
	var retryAt time.Time
	var retryKey string
	var failures int
	var runs sync.WaitGroup
	stop := func() {
		if cur != nil {
			cur.cancel()
			cur = nil
		}
	}
	defer runs.Wait()
	defer stop()
	explicit := false
	for {
		want, status, wantErr := t.wanted()
		switch {
		case wantErr != nil:
			// An unreadable session index says nothing about what is shared, so the
			// tunnel stays as it is until an evaluation can tell.
		case !want:
			stop()
			halted = ""
			if status.State == serverapi.RemoteTunnelDisabled {
				retryAt, retryKey, failures = time.Time{}, "", 0
			}
			t.setStatus(status.State, status.Detail)
		default:
			link, err := resolveAgentdLink()
			if err != nil {
				stop()
				t.setStatus(serverapi.RemoteTunnelOff, "not signed in to the platform")
				break
			}
			if cur != nil && cur.key == link.key {
				break
			}
			stop()
			// The delay holds only the credential that failed: a fresh `pw auth`
			// dials at the next evaluation, with its own count.
			if retryKey != link.key || explicit {
				failures = 0
			}
			if (halted == link.key || (retryKey == link.key && time.Now().Before(retryAt))) && !explicit {
				break
			}
			// Checked here rather than in serve so an unwritable state dir is
			// retried on the next evaluation instead of holding the tunnel down.
			machineId := t.server.machineId()
			if machineId == "" {
				t.setStatus(serverapi.RemoteTunnelOff, "cannot record this machine's id in the state directory")
				break
			}
			halted = ""
			retryAt = time.Time{}
			cur = t.start(ctx, link, machineId, ended, &runs)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			explicit = false
		case <-t.nudges:
			explicit = t.explicit.Swap(false)
		case end := <-ended:
			explicit = false
			if cur != end.run {
				continue
			}
			cur = nil
			// Only refusals in a row stretch the delay; a run that got through starts over.
			if retryKey != end.run.key || end.run.connected.Load() {
				failures = 0
			}
			failures++
			delay := agentdBackoff(failures)
			retryAt, retryKey = time.Now().Add(delay), end.run.key
			// Only a takeover holds the tunnel down: another live daemon owns this
			// machine id, and redialing would displace it in turn. Anything else,
			// a refused credential included, is retried on the next evaluation.
			switch {
			case end.reason == tunnel.TunnelExitReasonReplaced || end.reason == tunnel.TunnelDisplaceReasonOwnerChanged:
				halted = end.run.key
				t.setStatus(serverapi.RemoteTunnelOff, "another connection took over this machine")
			case end.reason != "":
				t.setStatus(serverapi.RemoteTunnelOff, retryingIn(end.reason, delay))
			case end.err != nil:
				t.setStatus(serverapi.RemoteTunnelOff, retryingIn(end.err.Error(), delay))
			default:
				t.setStatus(serverapi.RemoteTunnelOff, "")
			}
		}
	}
}

func retryingIn(reason string, delay time.Duration) string {
	return fmt.Sprintf("%s; retrying in %s", reason, delay.Round(time.Second))
}

func (t *agentdTunnel) start(ctx context.Context, link agentdLink, machineId string, ended chan<- agentdRunEnd, runs *sync.WaitGroup) *agentdRun {
	runCtx, cancel := context.WithCancel(ctx)
	run := &agentdRun{key: link.key, cancel: cancel}
	t.setStatus(serverapi.RemoteTunnelConnecting, "")
	runs.Go(func() {
		// Stays set only if serve panics: the loop must still hear this run end,
		// or it keeps the dead run as current and never dials again.
		end := agentdRunEnd{run: run, err: errAgentdTunnelPanicked}
		func() {
			defer recoverDaemonGoroutine("piko tunnel")
			end.reason, end.err = t.serve(runCtx, run, link, machineId)
		}()
		if runCtx.Err() != nil {
			return
		}
		select {
		case ended <- end:
		case <-ctx.Done():
		}
	})
	return run
}

func (t *agentdTunnel) serve(ctx context.Context, run *agentdRun, link agentdLink, machineId string) (string, error) {
	dial, insecureTLS := host.Current().PlatformDialer()
	quicEnabled := false
	if sdk := t.server.sdkClient(); sdk != nil {
		settings, err := sdk.GetPlatformSettings(ctx)
		advertised := err == nil && settings.QuicTunnelEnabled
		quicEnabled = tunnel.ResolveShouldTryQUIC(env.TunnelQUIC(), advertised) && strings.TrimSpace(env.PlatformProxyHost()) == ""
	}
	cfg := tunnel.AgentdServeConfig{
		MachineID:      machineId,
		Hostname:       currentHostname(),
		ClientVersion:  t.server.version,
		NetDialContext: dial,
		HandleStream:   t.streams.push,
		OnState: func(ev tunnel.AgentdEvent) {
			// A run already stopped finishes its handshake on its own goroutine;
			// its events would paint over the status of what replaced it.
			if ctx.Err() != nil {
				return
			}
			switch ev.State {
			case tunnel.AgentdConnected:
				run.connected.Store(true)
				t.setStatus(serverapi.RemoteTunnelConnected, "")
			case tunnel.AgentdReconnecting:
				t.setStatus(serverapi.RemoteTunnelConnecting, "reconnecting")
			default:
				t.setStatus(serverapi.RemoteTunnelConnecting, "")
			}
		},
		// An updated daemon taking over dials this machine's tunnel itself.
		Goodbye: func() bool { return t.server.handoff.Load() == nil },
	}
	return tunnel.ServeAgentd(ctx, link.host, link.token, cfg, insecureTLS, quicEnabled)
}

// wanted reports whether anything here is open to remote drive: the owner lets
// the web app start sessions, or some session, live or recorded, has /rc on.
func (t *agentdTunnel) wanted() (bool, serverapi.RemoteTunnel, error) {
	// Both daemons dial as this machine, so one still up here would displace the
	// successor's tunnel and leave none once this daemon exits.
	if t.server.handoff.Load() != nil {
		return false, serverapi.RemoteTunnel{State: serverapi.RemoteTunnelOff, Detail: "the updated daemon serves remote control"}, nil
	}
	policy := loadRemotePolicy()
	if !policy.selfConnect {
		return false, serverapi.RemoteTunnel{State: serverapi.RemoteTunnelDisabled, Detail: "self-connect is off in settings"}, nil
	}
	if policy.remoteStart {
		return true, serverapi.RemoteTunnel{}, nil
	}
	if t.server.anyLiveRemoteControl() {
		return true, serverapi.RemoteTunnel{}, nil
	}
	// Leased sessions go through the memo, not the disk index: this runs every
	// evaluation, and their transcripts move between them.
	summaries, _, err := ListSessionsAndLeases()
	if err != nil {
		return false, serverapi.RemoteTunnel{}, err
	}
	for _, summary := range summaries {
		if summary.RemoteControl {
			return true, serverapi.RemoteTunnel{}, nil
		}
	}
	return false, serverapi.RemoteTunnel{State: serverapi.RemoteTunnelOff}, nil
}

var resolveAgentdLink = func() (agentdLink, error) {
	if source, ok := host.Current().(host.TunnelCredentialSource); ok {
		server, key, token, err := source.TunnelCredential()
		if err != nil {
			return agentdLink{}, err
		}
		platform := platformAddr(server)
		if platform == "" || key == "" || token == nil {
			return agentdLink{}, errors.New("no platform credential")
		}
		return agentdLink{host: platform, key: platform + "\x00" + key, token: token}, nil
	}
	identity, err := resolvePlatformIdentity()
	if err != nil {
		return agentdLink{}, err
	}
	platform := platformAddr(identity.Server)
	if platform == "" {
		return agentdLink{}, errors.New("no platform credential")
	}
	if login, token, ok := host.Current().RenewedSignIn(); ok {
		return agentdLink{host: platform, key: platform + "\x00oauth\x00" + login, token: token}, nil
	}
	token := identity.Credential()
	if token == "" {
		return agentdLink{}, errors.New("no platform credential")
	}
	return agentdLink{host: platform, key: platform + "\x00" + token, token: tunnel.StaticToken(token)}, nil
}

func (s *appServer) remoteTunnelSnapshot() *serverapi.RemoteTunnel {
	if s == nil {
		return nil
	}
	return s.tunnel.snapshot()
}

func (s *appServer) anyLiveRemoteControl() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ls := range s.sessions {
		if ls.agent.RemoteControl() {
			return true
		}
	}
	return false
}

func (s *appServer) emitStateAll() {
	s.mu.Lock()
	sessions := make([]*liveSession, 0, len(s.sessions))
	for _, ls := range s.sessions {
		sessions = append(sessions, ls)
	}
	s.mu.Unlock()
	for _, ls := range sessions {
		ls.maybeEmitState()
	}
}

// remoteTunnelMarker stands in for X-PW-User when a tunnel request arrives
// without one; ingress always stamps it, so this only keeps the request remote.
const remoteTunnelMarker = "platform"

// forceRemote marks every request that arrived over the tunnel as remote, so
// the remote gate applies whatever the platform sent.
func forceRemote(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(serverapi.UserHeader) == "" {
			r.Header.Set(serverapi.UserHeader, remoteTunnelMarker)
		}
		r.Header.Del(daemonForwardedHeader)
		next.ServeHTTP(w, r)
	})
}

// streamListener hands tunnel streams to an http.Server.
type streamListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newStreamListener() *streamListener {
	return &streamListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *streamListener) push(conn net.Conn) {
	select {
	case l.conns <- conn:
	case <-l.closed:
		conn.Close()
	}
}

func (l *streamListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *streamListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *streamListener) Addr() net.Addr { return streamAddr{} }

type streamAddr struct{}

func (streamAddr) Network() string { return "pw-tunnel" }
func (streamAddr) String() string  { return "pw-tunnel" }
