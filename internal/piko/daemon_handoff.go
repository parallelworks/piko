package piko

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/hostkey"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/rs/zerolog"
)

// When pw is updated under a running daemon, the daemon starts its successor
// from the new binary on the same listening socket, so no client sees a gap,
// and keeps only the sessions it cannot move mid-turn. It releases each one
// once it settles, while the successor forwards their requests to it on a
// socket of its own, and exits when it holds none. A turn or background task
// doing nothing but waiting out a usage limit ends its wait so its session
// moves, and the successor waits on in a turn or task run of its own.

// daemonForwardedHeader marks a request another daemon forwarded, which the
// receiver serves itself rather than forwarding again.
const daemonForwardedHeader = "X-Pw-Daemon-Forwarded"

var (
	handoffCheckInterval   = 5 * time.Second
	handoffReleaseInterval = time.Second
	handoffReadyTimeout    = 30 * time.Second
	// handoffDrainWait lets requests the old daemon relays to its successor
	// finish before it exits; a `!` command runs for as long as its request.
	handoffDrainWait = 10 * time.Minute
	// A turn ending its wait for the handoff is briefly at work, so only a session held this long takes its waits back.
	handoffHoldGrace = 5 * time.Second
	// lockPollInterval bounds how long the socket lock sits free between the
	// daemon handing over letting go of it and its successor taking it.
	lockPollInterval = 100 * time.Millisecond
	peerRowsTTL      = time.Second
)

// daemonHandoff is the old daemon's side of a handoff in progress.
type daemonHandoff struct {
	// mainSocket is where the successor accepts, and where this daemon sends
	// every request for a session it no longer runs.
	mainSocket string
	// keepsTaskWaits marks a successor that would drop the waits background tasks hand over, so they wait on here.
	keepsTaskWaits bool
	// keepsCommands marks a successor too old to pick up a running background command, whose session stays here.
	keepsCommands bool
	// complete is set once nothing is left here, so the exit that follows
	// leaves the daemons this one handed over to running.
	complete atomic.Bool
}

// peerSocketPath is where a daemon handing its sessions over takes the
// requests its successor forwards for them.
func peerSocketPath(pid int) (string, error) {
	return peerSocketPathFor(hostkey.Current(), pid)
}

func peerSocketPathFor(key string, pid int) (string, error) {
	path, err := appdirs.StatePath(fmt.Sprintf("code-%s.peer-%d.sock", key, pid))
	if err != nil {
		return "", err
	}
	if len(path) > maxUnixSocketPath {
		return "", fmt.Errorf("socket path %q exceeds the unix socket path limit", path)
	}
	return path, nil
}

// peerSockets lists the sockets of daemons on this machine that are handing
// sessions over, other than this process's own: under its key, and under the
// hostname an older build handing over named its socket by.
func peerSockets() []string {
	var out []string
	for _, key := range slices.Compact([]string{hostkey.Current(), currentHostname()}) {
		out = append(out, peerSocketsFor(key)...)
	}
	return out
}

func peerSocketsFor(key string) []string {
	// Listed rather than globbed: a state dir under a path holding [, * or ?
	// would read as a pattern and match nothing.
	sample, err := peerSocketPathFor(key, 0)
	if err != nil {
		return nil
	}
	dir, prefix := filepath.Dir(sample), strings.TrimSuffix(filepath.Base(sample), "0.sock")
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, entry := range entries {
		rest, hasPrefix := strings.CutPrefix(entry.Name(), prefix)
		pid, hasSuffix := strings.CutSuffix(rest, ".sock")
		if !hasPrefix || !hasSuffix {
			continue
		}
		if n, err := strconv.Atoi(pid); err == nil && n != os.Getpid() {
			out = append(out, filepath.Join(dir, entry.Name()))
		}
	}
	return out
}

// sessionPath splits a /v1/sessions request path: ok reports the collection or
// one of its sessions, and id names the session, empty for the collection.
func sessionPath(path string) (id string, ok bool) {
	rest, ok := strings.CutPrefix(path, "/v1/sessions")
	if !ok || (rest != "" && !strings.HasPrefix(rest, "/")) {
		return "", false
	}
	id, _, _ = strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	return id, true
}

// forwardToDaemon relays r to the daemon listening on socket, marked so that
// daemon serves it itself.
func forwardToDaemon(socket string, w http.ResponseWriter, r *http.Request) {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", "daemon", "daemon"
			pr.Out.Header.Set(daemonForwardedHeader, "1")
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
			// Closes the connection after the answer. DisableKeepAlives would ask the other daemon to close it, which
			// it then does without reading the rest of the body, and the failed write can win over its answer.
			MaxIdleConnsPerHost: -1,
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			problem.Write(w, problems.LiveElsewhere.New("the piko daemon running this session did not answer; try again").WithCause(err))
		},
	}
	proxy.ServeHTTP(w, r)
}

// leasePeer is the socket of the daemon on this machine that holds lease: its
// peer socket while it hands its sessions over, otherwise the daemon socket it
// answers on. The holder names its peer socket by the same key it writes into
// its leases; an older build's leases carry only the hostname.
func (s *appServer) leasePeer(lease *SessionLease) (string, bool) {
	if lease == nil || lease.Host == "" || !lease.local() || lease.sameProcess() || lease.stale() {
		return "", false
	}
	if socket, err := peerSocketPathFor(cmp.Or(lease.Machine, lease.Host), lease.Pid); err == nil {
		if _, err := os.Stat(socket); err == nil {
			return socket, true
		}
	}
	return s.localDaemon(lease.Pid)
}

// localDaemonsTTL is how long the daemons found on this machine's sockets are
// kept before the sockets are asked again.
const localDaemonsTTL = 2 * time.Second

// localDaemons are the other daemons answering on a socket in the state dir,
// by pid. Only daemons take leases, so one is looked for when a live process
// here holds a lease and is not handing over: a client that missed the
// running daemon's socket started a second, or an older build's daemon took
// its socket back from a successor that had already handed on.
type localDaemons struct {
	mu        sync.Mutex
	at        time.Time
	sockets   map[int]string
	following map[string]bool
}

// localDaemon is the daemon socket the daemon running as pid answers on. It
// follows the list changes of each daemon it finds, whose rows this daemon's
// listing takes from it.
func (s *appServer) localDaemon(pid int) (string, bool) {
	d := &s.daemons
	d.mu.Lock()
	defer d.mu.Unlock()
	if time.Since(d.at) >= localDaemonsTTL {
		// Not the request's context: one that is cancelled mid-read would
		// leave every session of the daemon it missed live elsewhere until
		// the next read.
		d.sockets, d.at = otherDaemons(s.ctx), time.Now()
		for _, socket := range d.sockets {
			if d.following[socket] {
				continue
			}
			if d.following == nil {
				d.following = map[string]bool{}
			}
			d.following[socket] = true
			go func() {
				s.followPeerList(s.ctx, socket)
				d.mu.Lock()
				delete(d.following, socket)
				d.mu.Unlock()
			}()
		}
	}
	socket, ok := d.sockets[pid]
	return socket, ok
}

// otherDaemons asks every piko socket in the state dir which process
// answers on it. They are listed, not named: a daemon an older build started
// answers on a socket named after a hostname the machine no longer has. A
// socket another machine sharing the state dir bound refuses the connection.
// A daemon speaking another protocol is left out: a handoff never crosses
// protocols either, so requests are only ever sent on to a daemon that reads
// them as this one does.
func otherDaemons(ctx context.Context) map[int]string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out := map[int]string{}
	for socket, status := range daemonsOn(ctx, statedirs.Sockets()) {
		if status.Pid == os.Getpid() || status.ProtocolVersion != serverapi.ProtocolVersion {
			continue
		}
		// One daemon can answer on several; the same one is kept each time,
		// so its list is followed once.
		if kept, found := out[status.Pid]; !found || socket < kept {
			out[status.Pid] = socket
		}
	}
	return out
}

// daemonsOn asks each of sockets at once for the status of the daemon answering on it.
func daemonsOn(ctx context.Context, sockets []string) map[string]serverapi.Status {
	var mu sync.Mutex
	var asking sync.WaitGroup
	out := map[string]serverapi.Status{}
	for _, socket := range sockets {
		asking.Go(func() {
			status, ok := askDaemon[serverapi.Status](ctx, socket, "/v1/status")
			if !ok {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			out[socket] = status
		})
	}
	asking.Wait()
	return out
}

// successorTakesTaskWaits reports that the daemon on socket says it goes on with the waits background tasks hand over.
func successorTakesTaskWaits(ctx context.Context, socket string) bool {
	return successorStatus(ctx, socket).HandoffTaskWaits
}

// successorTakesCommands reports that the daemon on socket says it goes on with the background commands left running.
func successorTakesCommands(ctx context.Context, socket string) bool {
	return successorStatus(ctx, socket).HandoffCommands
}

func successorStatus(ctx context.Context, socket string) serverapi.Status {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	status, _ := askDaemon[serverapi.Status](ctx, socket, "/v1/status")
	return status
}

// askDaemon reads path from the daemon on socket, marked so that daemon
// answers it itself.
func askDaemon[T any](ctx context.Context, socket, path string) (T, bool) {
	var out T
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://daemon"+path, nil)
	if err != nil {
		return out, false
	}
	req.Header.Set(daemonForwardedHeader, "1")
	resp, err := peerClient(socket).Do(req)
	if err != nil {
		return out, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&out) != nil {
		var none T
		return none, false
	}
	return out, true
}

// peerMiddleware sends each request to the daemon running its session. On the
// daemon handing over, everything but its own sessions goes to the successor;
// on any other, a session another daemon on this machine holds goes to it.
func (s *appServer) peerMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := sessionPath(r.URL.Path)
		forwarded := r.Header.Get(daemonForwardedHeader) != ""
		if h := s.handoff.Load(); h != nil {
			if (forwarded && id == "") || (id != "" && s.get(id) != nil) {
				next.ServeHTTP(w, r)
				return
			}
			if id != "" {
				// A release tearing the session down holds its create claim until the
				// lease is gone, so the successor can adopt it once this returns; an
				// adoption here that held it instead leaves the session hosted here.
				s.beginCreate(id)()
				if s.get(id) != nil {
					next.ServeHTTP(w, r)
					return
				}
			}
			forwardToDaemon(h.mainSocket, w, r)
			return
		}
		if !forwarded && checkSessionId(id) == nil && s.get(id) == nil {
			if lease, ok := ReadSessionLease(id); ok {
				if socket, ok := s.leasePeer(lease); ok {
					if refusesRemoteShell(r) {
						writeStatusError(w, errRemoteShellOff)
						return
					}
					forwardToDaemon(socket, w, r)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// handoffSettledLocked reports what claimEvictableLocked does, minus the
// watchers, the schedules and the quiet window: a session whose open windows
// reconnect to the successor can move, and so can one the successor adopts to
// run its schedules, but not one running a turn, a goal or a background
// command. The caller holds ls.mu and has checked handoffMovable.
func (ls *liveSession) handoffSettledLocked() bool {
	return !ls.turnActive && ls.quietBesidesTurnLocked()
}

// quietBesidesTurnLocked reports nothing but a turn could keep the session from moving.
func (ls *liveSession) quietBesidesTurnLocked() bool {
	if ls.closed || ls.forking || ls.goalPending || len(ls.queued) > 0 || len(ls.childTurns) > 0 || ls.localShells > 0 {
		return false
	}
	for _, p := range ls.approvals {
		if !p.answered {
			return false
		}
	}
	return true
}

// handoffMovable checks what lives outside the session lock, before it is taken. A background task still counts between
// its turn and its outcome, so a wait it ended for the handoff is in the session's record.
func (ls *liveSession) handoffMovable() bool {
	if ls.server != nil {
		if h := ls.server.handoff.Load(); h != nil && h.keepsCommands && ls.agent.shellTasks.unsettled() {
			return false
		}
	}
	return ls.agent.readyForHandoff() && !ls.agent.GoalStatus().Active
}

// handOffLimitWait ends the usage-limit and outage waits of the main turn and background subagents when they are all the
// session is doing, so it can move; a session held here for handoffHoldGrace takes back the waits it handed over.
func (ls *liveSession) handOffLimitWait() {
	goal := ls.agent.GoalStatus().Active
	children, ok := ls.agent.waitingSubagents()
	if len(children) > 0 && !ls.taskWaitsMove() {
		ok = false
	}
	outage := ls.agent.outageWaiting.Load()
	ls.mu.Lock()
	closed := ls.closed
	turnWaits := ls.turnActive && (ls.waitingForUsageLimit || outage)
	movable := ok && !goal && ls.quietBesidesTurnLocked() && (!ls.turnActive || turnWaits)
	if movable {
		ls.heldSince = time.Time{}
	} else if ls.heldSince.IsZero() {
		ls.heldSince = time.Now()
	}
	held := !movable && time.Since(ls.heldSince) >= handoffHoldGrace
	ls.mu.Unlock()
	if held && !closed {
		ls.keepHandedOffWaits()
	}
	if !movable {
		return
	}
	for _, child := range children {
		child.limitWaitHandoff.Store(true)
	}
	if turnWaits {
		ls.agent.limitWaitHandoff.Store(true)
	}
}

// taskWaitsMove reports that the session's successor goes on with the waits its background tasks hand over.
func (ls *liveSession) taskWaitsMove() bool {
	if ls.server == nil {
		return true
	}
	h := ls.server.handoff.Load()
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return h == nil || !h.keepsTaskWaits && ls.rejectedHandoff != h
}

// claimHandoff closes a session that can move to the successor.
func (ls *liveSession) claimHandoff() bool {
	if !ls.taskControls.TryLock() {
		return false
	}
	defer ls.taskControls.Unlock()
	if !ls.handoffMovable() {
		return false
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if !ls.handoffSettledLocked() {
		return false
	}
	ls.closed = true
	return true
}

// takeWatchers detaches the session's open feeds, so teardown leaves them open.
func (ls *liveSession) takeWatchers() map[chan serverapi.StreamEvent]struct{} {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	watchers := ls.watchers
	ls.watchers = map[chan serverapi.StreamEvent]struct{}{}
	return watchers
}

// releaseForHandoff unloads ls if it can move, as idle eviction would, but
// keeps a session nobody has used: its window is still open on it. The
// successor gets its unload record while the lease still keeps it from
// adopting the session, and adopts it right after if schedules run in it or a
// window is open on it: a redialed feed doesn't adopt, so the window's
// commands would find the session not live. Its feeds close only after the
// lease is gone, so the windows redial straight to the successor rather than
// back here.
func (s *appServer) releaseForHandoff(ctx context.Context, h *daemonHandoff, ls *liveSession) {
	id := ls.currentId()
	adopt, released := func() (bool, bool) {
		release := s.beginCreate(id)
		defer release()
		var aliases []string
		if !s.claimForUnload(ls, func() bool {
			if ls.id != id || !ls.claimHandoff() {
				return false
			}
			for old, held := range s.clearedTo {
				if held == ls {
					aliases = append(aliases, old)
				}
			}
			return true
		}) {
			return false, false
		}
		record := ls.unloadRecord()
		if len(record.taskWaits) > 0 {
			record.taskHandoff = textutil.RandomHex(16)
		}
		handover := handedOver(record)
		handover.Sends = s.sends.handOver(id)
		ack := h.toSuccessor(ctx, id, "handoff", handover)
		if record.taskHandoff != "" && (ack != record.taskHandoff || s.handoff.Load() != h || !ls.agent.commitTaskHandoff(ack)) {
			s.retainTaskWaits(ls, aliases, h)
			return false, false
		}
		scheduled := ls.schedules != nil && ls.schedules.active()
		if ls.schedules != nil {
			ls.schedules.unbind()
		}
		watchers := ls.takeWatchers()
		ls.teardown(reasonIdle)
		for ch := range watchers {
			close(ch)
		}
		commands := false
		if root, err := savedCommandsPath(id); err == nil {
			commands = len(unreportedCommands(root)) > 0
		}
		return scheduled || commands || record.limitWait != nil || len(record.taskWaits) > 0 || len(watchers) > 0, true
	}()
	if released && adopt {
		h.toSuccessor(ctx, id, "adopt", nil)
	}
}

// A lost reply leaves a record on the successor; only the acknowledged one gets a matching transcript header.
func (a *Agent) commitTaskHandoff(token string) bool {
	a.headerMu.Lock()
	defer a.headerMu.Unlock()
	if a.session == nil {
		return false
	}
	a.session.TaskHandoff = token
	if err := a.saveHeaderPreservingUpdatedAtLocked(); err != nil {
		a.session.TaskHandoff = ""
		return false
	}
	return true
}

// The create claim still excludes adoption. The lease, feeds and scheduler never left this session.
func (s *appServer) retainTaskWaits(ls *liveSession, aliases []string, h *daemonHandoff) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		ls.teardown(reasonOther)
		return
	}
	ls.mu.Lock()
	ls.closed = false
	ls.rejectedHandoff = h
	ls.mu.Unlock()
	s.sessions[ls.id] = ls
	for _, old := range aliases {
		if s.sessions[old] == nil && s.clearedTo[old] == nil {
			s.clearedTo[old] = ls
		}
	}
	s.adoptPendingLocked(ls)
	s.lists.notify(ls.id)
	s.mu.Unlock()
	ls.keepHandedOffWaits()
}

// releaseSettled releases every session that can move and reports whether
// anything is left here.
func (s *appServer) releaseSettled(ctx context.Context, h *daemonHandoff) (remaining bool) {
	// Viewers parked on sessions this daemon does not host, and list feeds,
	// would never hear what the successor runs, so they reconnect to it.
	s.mu.Lock()
	pending := s.takePendingLocked()
	live := slices.Collect(maps.Values(s.sessions))
	s.mu.Unlock()
	closeParked(pending)
	s.lists.closeLocal()
	for _, ls := range live {
		func() {
			defer ls.guardSession("the handoff")
			ls.handOffLimitWait()
			s.releaseForHandoff(ctx, h, ls)
		}()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions) > 0 || len(s.creating) > 0 || s.pendingTaskHandoffsLocked() > 0
}

func (s *appServer) pendingTaskHandoffsLocked() int {
	pending := 0
	for _, prev := range s.unloaded {
		if prev.hasTaskHandoff() {
			pending++
		}
	}
	return pending
}

// drainForHandoff releases sessions as they settle, then shuts this daemon down.
func (s *appServer) drainForHandoff(ctx context.Context, h *daemonHandoff) {
	ticker := time.NewTicker(handoffReleaseInterval)
	defer ticker.Stop()
	for s.releaseSettled(ctx, h) {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if s.handoff.Load() != h {
			return
		}
	}
	h.complete.Store(true)
	s.requestShutdown()
}

// handedOverSession is a session's unload record on its way to the successor.
type handedOverSession struct {
	Mode          string            `json:"mode"`
	Effort        string            `json:"effort,omitempty"`
	Allocation    string            `json:"allocation,omitempty"`
	RemoteControl bool              `json:"remoteControl,omitempty"`
	TerminalEnv   map[string]string `json:"terminalEnv,omitempty"`
	SelfWake      *selfPacedWake    `json:"selfWake,omitempty"`
	AddDirs       []string          `json:"addDirs,omitempty"`
	// LastLocal is the other way round from unloadedSession's lastRemote, so a daemon that doesn't send it reads as remote,
	// whose permissions are the narrower.
	LastLocal bool `json:"lastLocal,omitempty"`
	// LimitWait is the usage-limit or outage wait the main turn ended to move, which the successor resumes.
	LimitWait *handedOffLimitWait `json:"limitWait,omitempty"`
	// TaskWaits are the waits background tasks ended to move, which the successor resumes in their subagents.
	TaskWaits   []handedOffTaskWait `json:"taskWaits,omitempty"`
	TaskHandoff string              `json:"taskHandoff,omitempty"`
	// StartHooksHeld is a session nothing ran in yet, whose first turn fires its start hooks on the successor.
	StartHooksHeld bool `json:"startHooksHeld,omitempty"`
	// Sends are the sends this daemon answered, which the successor answers alike.
	Sends []handedOverSend `json:"sends,omitempty"`
}

func handedOver(record unloadedSession) handedOverSession {
	return handedOverSession{
		Mode:           record.mode.String(),
		Effort:         record.effort,
		Allocation:     record.allocation,
		RemoteControl:  record.remoteControl,
		TerminalEnv:    record.terminalEnv,
		SelfWake:       record.selfWake,
		AddDirs:        record.addDirs,
		LastLocal:      !record.lastRemote,
		LimitWait:      record.limitWait,
		TaskWaits:      record.taskWaits,
		TaskHandoff:    record.taskHandoff,
		StartHooksHeld: record.startHooksHeld,
	}
}

const taskHandoffAck = "X-Pw-Task-Handoff"

// Older successors return 204 even when they ignore task waits.
func (h *daemonHandoff) toSuccessor(ctx context.Context, id, action string, body any) string {
	payload, err := json.Marshal(body)
	if err != nil {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://daemon/v1/sessions/"+url.PathEscape(id)+"/"+action, bytes.NewReader(payload))
	if err != nil {
		return ""
	}
	req.Header.Set(daemonForwardedHeader, "1")
	req.Header.Set("Content-Type", "application/json")
	resp, err := peerClient(h.mainSocket).Do(req)
	if err != nil {
		return ""
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return ""
	}
	return resp.Header.Get(taskHandoffAck)
}

// handoffRequest is the session a daemon handing over names, or false for a
// request from anything else, which these routes do not exist for.
func handoffRequest(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := chi.URLParam(r, "id")
	if r.Header.Get(daemonForwardedHeader) == "" || r.Header.Get(serverapi.UserHeader) != "" || checkSessionId(id) != nil {
		http.NotFound(w, r)
		return "", false
	}
	return id, true
}

// handleHandoffRecord keeps the unload record of a session the daemon handing
// over is about to release, so adopting it here resumes it as it ran there.
func (s *appServer) handleHandoffRecord(w http.ResponseWriter, r *http.Request) {
	id, ok := handoffRequest(w, r)
	if !ok {
		return
	}
	var in handedOverSession
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		problem.Write(w, problem.Status(http.StatusBadRequest, "invalid handoff record").WithCause(err))
		return
	}
	mode, ok := permissions.ParseMode(in.Mode)
	if !ok {
		problem.Write(w, problem.Status(http.StatusBadRequest, fmt.Sprintf("invalid permission mode %q", in.Mode)))
		return
	}
	// A task can start after preflight, and a build missing its backend would fall back to native.
	for _, wait := range in.TaskWaits {
		if wait.Backend != "" && backends.ForModel(wait.Model).Name() != wait.Backend {
			problem.Write(w, problem.Status(http.StatusConflict, fmt.Sprintf("cannot resume task %q on backend %q", wait.Task, wait.Backend)))
			return
		}
	}
	record := unloadedSession{
		mode:           mode,
		effort:         in.Effort,
		allocation:     in.Allocation,
		remoteControl:  in.RemoteControl,
		terminalEnv:    in.TerminalEnv,
		selfWake:       in.SelfWake,
		addDirs:        in.AddDirs,
		lastRemote:     !in.LastLocal,
		limitWait:      in.LimitWait,
		taskWaits:      in.TaskWaits,
		taskHandoff:    in.TaskHandoff,
		startHooksHeld: in.StartHooksHeld,
	}
	if record.hasTaskHandoff() {
		lease, ok := ReadSessionLease(id)
		if !ok || !lease.local() || lease.Token == "" {
			problem.Write(w, problem.Status(http.StatusServiceUnavailable, "cannot verify the task sender's lease"))
			return
		}
		record.taskLeaseToken = lease.Token
	}
	if !s.rememberUnload(id, record) {
		problem.Write(w, problem.Status(http.StatusServiceUnavailable, "daemon is handing over or shutting down"))
		return
	}
	s.sends.takeOver(id, in.Sends)
	s.awaitCommands(id) // The daemon handing over may be gone before it asks for a session that left a command to be loaded.
	if record.hasTaskHandoff() {
		w.Header().Set(taskHandoffAck, in.TaskHandoff)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleHandoffAdopt hosts a released session the daemon handing over had
// work left in or a window open on, which might otherwise not be adopted until
// it is opened. The idle sweep tries again to load one that fails to load.
func (s *appServer) handleHandoffAdopt(w http.ResponseWriter, r *http.Request) {
	id, ok := handoffRequest(w, r)
	if !ok {
		return
	}
	if _, err := s.ensureLive(id, "", false); err != nil {
		s.loadFailed(id, err)
		writeStatusError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// stopPeers asks every daemon still handing sessions over on this host to
// stop, for a shutdown that stops this machine's daemon outright.
func stopPeers(ctx context.Context) {
	for _, socket := range peerSockets() {
		stopDaemonAt(ctx, socket)
	}
}

// stopDaemonAt asks the daemon accepting on socket to stop.
func stopDaemonAt(ctx context.Context, socket string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://daemon/v1/shutdown", nil)
	if err != nil {
		return
	}
	req.Header.Set(daemonForwardedHeader, "1")
	if resp, err := peerClient(socket).Do(req); err == nil {
		resp.Body.Close()
	}
}

func peerClient(socket string) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives: true,
		},
	}
}

// handedOverRows reads the rows of the sessions leases show another daemon on
// this machine running, from that daemon's own listing, which knows their
// live state. One handing over answers its successor from its own registry,
// and a daemon asked for its rows is asked for its own only, so two never ask
// each other.
func (s *appServer) handedOverRows(ctx context.Context, leases map[string]*SessionLease) map[string]serverapi.Session {
	if s.handoff.Load() != nil {
		return nil
	}
	held := map[string][]string{}
	for id, lease := range leases {
		if socket, ok := s.leasePeer(lease); ok {
			held[socket] = append(held[socket], id)
		}
	}
	if len(held) == 0 {
		return nil
	}
	out := map[string]serverapi.Session{}
	for socket, ids := range held {
		for _, row := range s.peerRows.get(ctx, socket) {
			if slices.Contains(ids, row.Id) {
				out[row.Id] = row
			}
		}
	}
	return out
}

type peerRowCache struct {
	mu   sync.Mutex
	rows map[string]cachedPeerRows
}

type cachedPeerRows struct {
	rows []serverapi.Session
	at   time.Time
}

// get is the listing of the daemon on socket, read again once the copy here
// is older than peerRowsTTL or that daemon reports a change.
func (c *peerRowCache) get(ctx context.Context, socket string) []serverapi.Session {
	c.mu.Lock()
	cached, ok := c.rows[socket]
	c.mu.Unlock()
	if ok && time.Since(cached.at) < peerRowsTTL {
		return cached.rows
	}
	rows, ok := askDaemon[[]serverapi.Session](ctx, socket, "/v1/sessions?own=true")
	if !ok {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rows == nil {
		c.rows = map[string]cachedPeerRows{}
	}
	c.rows[socket] = cachedPeerRows{rows: rows, at: time.Now()}
	return rows
}

func (c *peerRowCache) forget(socket string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.rows, socket)
}

// followPeerLists relays each handing-over daemon's list changes to this
// daemon's subscribers, whose rows for those sessions come from it.
func (s *appServer) followPeerLists(ctx context.Context) {
	for _, socket := range peerSockets() {
		go s.followPeerList(ctx, socket)
	}
}

func (s *appServer) followPeerList(ctx context.Context, socket string) {
	defer recoverDaemonGoroutine("following another daemon's list")
	dialer := &websocket.Dialer{
		NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		HandshakeTimeout: 10 * time.Second,
	}
	conn, resp, err := dialer.DialContext(ctx, "ws://daemon/v1/events", http.Header{daemonForwardedHeader: {"1"}})
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		return
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	for {
		var ev serverapi.SessionsChangedEvent
		if err := conn.ReadJSON(&ev); err != nil {
			return
		}
		if len(ev.Ids) > 0 {
			s.peerRows.forget(socket)
			s.lists.relay(ev.Ids...)
		}
	}
}

// serveListener is (*http.Server).Serve; tests replace it to have it start late.
var serveListener = (*http.Server).Serve

// socketServer serves the daemon's sockets. An http.Server that shuts down closes only the listeners Serve has
// registered, and Serve runs in its own goroutine, so this keeps the listeners it is given and closes them itself.
type socketServer struct {
	http.Server
	mu        sync.Mutex
	listeners []net.Listener
	stopped   bool
}

// start serves ln until Shutdown. ended, if not nil, gets the error Serve returns. A server that has stopped closes ln
// instead, and doesn't call ended.
func (s *socketServer) start(ln net.Listener, ended func(error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		_ = ln.Close()
		return
	}
	s.listeners = append(s.listeners, ln)
	serve := serveListener
	go func() {
		err := serve(&s.Server, ln)
		if ended != nil {
			ended(err)
		}
	}()
}

// Shutdown closes listeners that may be closed already, by Serve or for a successor. A Unix listener unlinks its path
// only the first time, before it stops accepting, and another daemon binds the path only once nothing accepts there,
// so closing one again never removes that daemon's socket.
func (s *socketServer) Shutdown(ctx context.Context) error {
	err := s.Server.Shutdown(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	for _, ln := range s.listeners {
		_ = ln.Close()
	}
	return err
}

// daemonListener is the main socket's listener; handedOver marks the one this
// daemon closed for its successor, whose Serve returning is no failure.
type daemonListener struct {
	net.Listener
	handedOver atomic.Bool
}

// mainListener is the daemon socket's current listener, which a successor
// that dies takes back to this daemon.
type mainListener struct {
	mu sync.Mutex
	ln *daemonListener
	// aliases are the other sockets this daemon answers on: the ones older
	// builds named, which their clients and daemons still look for it at.
	aliases []net.Listener
	serve   func(*daemonListener)
	socket  string
}

func (m *mainListener) current() (*daemonListener, []net.Listener) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ln, m.aliases
}

// relisten binds the socket again once nothing accepts on it. The aliases
// went with the successor.
func (m *mainListener) relisten(ctx context.Context) error {
	if err := removeStaleSocket(ctx, m.socket); err != nil {
		return err
	}
	ln, err := listenOwnerOnly(ctx, m.socket)
	if err != nil {
		return err
	}
	dl := &daemonListener{Listener: ln}
	m.mu.Lock()
	m.ln, m.aliases = dl, nil
	m.mu.Unlock()
	m.serve(dl)
	return nil
}

// unlinkOnClose sets whether closing each of listeners removes its socket file.
func unlinkOnClose(listeners []net.Listener, unlink bool) {
	for _, ln := range listeners {
		if unix, ok := ln.(*net.UnixListener); ok {
			unix.SetUnlinkOnClose(unlink)
		}
	}
}

// A new daemon could take the lease before we adopt the waits only we have. Exclude new acknowledgements under the same lock.
func (s *appServer) beginHandoff() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.pendingTaskHandoffsLocked() > 0 {
		return false
	}
	s.handingOver.Store(true)
	return true
}

// watchForUpdate hands the daemon over once pw is updated under it, or to a successor a local client starts.
func (s *appServer) watchForUpdate(ctx context.Context, server *socketServer, main *mainListener) {
	if !handoffSupported {
		return
	}
	ticker := time.NewTicker(handoffCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-s.successorRequests:
			req.done <- s.handOverToClient(ctx, server, main, req)
			continue
		case <-ticker.C:
		}
		// An account sign-in polls this daemon by an id only it knows, so
		// one in progress finishes here first.
		if s.handoff.Load() != nil || !s.executableReplaced() || s.refusedBinary() || s.signingIn() || loginSessionEnded() {
			continue
		}
		if !s.beginHandoff() {
			continue
		}
		if s.replacementLacksBackends(ctx) {
			s.handingOver.Store(false)
			s.refuseBinary()
			continue
		}
		if err := s.handOver(ctx, server, main, updatedBuild{s}); err != nil {
			s.handingOver.Store(false)
			s.refuseBinary()
			fmt.Fprintf(os.Stderr, "piko daemon: staying on this build until it is idle: %v\n", err)
		}
	}
}

func (s *appServer) handOverToClient(ctx context.Context, server *socketServer, main *mainListener, req *successorRequest) error {
	if s.handoff.Load() != nil || s.signingIn() || !s.beginHandoff() {
		return problem.Status(http.StatusConflict, "the daemon is handing over already, or is waiting on an account sign-in or a background task; try again once it finishes")
	}
	if missing := missingBackends(s.backendNeeds(), serverapi.Status{Backends: req.backends}); len(missing) > 0 {
		s.handingOver.Store(false)
		return problem.Status(http.StatusConflict, fmt.Sprintf("%s lacks the %s backend this daemon's sessions use", req.executable, strings.Join(missing, ", ")))
	}
	if err := s.handOver(ctx, server, main, req); err != nil {
		s.handingOver.Store(false)
		fmt.Fprintf(os.Stderr, "piko daemon: could not hand over to the daemon a client started from %s: %v\n", req.executable, err)
		return err
	}
	return nil
}

type successor interface {
	start(ctx context.Context, ln net.Listener, aliases []net.Listener) (exited <-chan error, err error)
	lost(err error)
}

type updatedBuild struct{ s *appServer }

func (u updatedBuild) start(ctx context.Context, ln net.Listener, aliases []net.Listener) (<-chan error, error) {
	return startSuccessor(ctx, u.s.execPath, ln, aliases)
}

func (u updatedBuild) lost(err error) {
	fmt.Fprintf(os.Stderr, "piko daemon: the updated daemon exited (%v); serving the socket again\n", err)
	u.s.refuseBinary()
}

const (
	successorUpgrade  = "pw-daemon-successor"
	takeoverHeader    = "X-Pw-Daemon-Takeover"
	hostKeyHeader     = "X-Pw-Daemon-Host-Key"
	successorSend     = "send"
	successorStarted  = "started"
	successorReady    = "ready"
	successorFailed   = "failed"
	successorTookOver = "ok"
)

type successorBody struct {
	Executable string   `json:"executable"`
	Backends   []string `json:"backends"`
}

type successorRequest struct {
	executable string
	backends   []string
	w          http.ResponseWriter
	conn       net.Conn
	rw         *bufio.ReadWriter
	done       chan error
}

func (req *successorRequest) lost(err error) {
	fmt.Fprintf(os.Stderr, "piko daemon: the daemon a client started from %s exited (%v); serving the socket again\n", req.executable, err)
}

func (req *successorRequest) finish(err error) {
	if req.conn == nil {
		if p, ok := errors.AsType[*problem.Problem](err); ok {
			problem.Write(req.w, p)
		} else if err != nil {
			problem.Write(req.w, problem.Status(http.StatusInternalServerError, "the daemon could not hand over; its log says why").WithCause(err))
		}
		return
	}
	defer req.conn.Close()
	if err == nil {
		_, _ = req.rw.WriteString(successorTookOver + "\n")
		_ = req.rw.Flush()
	}
}

func (s *appServer) handleSuccessor(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(serverapi.UserHeader) != "" || r.Header.Get(daemonForwardedHeader) != "" || !strings.EqualFold(r.Header.Get("Upgrade"), successorUpgrade) {
		http.NotFound(w, r)
		return
	}
	var in successorBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil || in.Executable == "" || len(in.Backends) == 0 {
		problem.Write(w, problem.Status(http.StatusBadRequest, "invalid successor request"))
		return
	}
	if !handoffSupported || !loginSessionEnded() {
		problem.Write(w, problem.Status(http.StatusConflict, "this daemon still has its login session"))
		return
	}
	req := &successorRequest{executable: in.Executable, backends: in.Backends, w: w, done: make(chan error, 1)}
	select {
	case s.successorRequests <- req:
	case <-r.Context().Done():
		return
	case <-time.After(handoffReadyTimeout):
		problem.Write(w, problem.Status(http.StatusServiceUnavailable, "the daemon is not taking a successor"))
		return
	}
	req.finish(<-req.done)
}

// refusedBinary reports that the binary now at the daemon's path already
// failed to take over.
func (s *appServer) refusedBinary() bool {
	return s.handoffRefused.at(s.execPath)
}

func (s *appServer) refuseBinary() {
	s.handoffRefused.refuse(s.execPath)
}

// replacementLacksBackends reports, and logs, that the pw now at the daemon's
// path lacks a backend this daemon's sessions or a Claude Code sign-in need,
// or could not say which backends it has.
func (s *appServer) replacementLacksBackends(ctx context.Context) bool {
	needs := s.backendNeeds()
	if len(needs) == 0 {
		return false
	}
	log := zerolog.Ctx(ctx)
	replacement, err := replacementBackends(ctx, s.execPath)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn().Err(err).Msg("Could not ask the updated pw which backends it has; the piko daemon stays on this build until it is idle")
		}
		return true
	}
	missing := missingBackends(needs, replacement)
	for _, name := range missing {
		log.Warn().Str("backend", name).Int("sessions", needs[name]).Msg("The updated pw lacks a backend in use here; the piko daemon stays on this build until it is idle")
	}
	return len(missing) > 0
}

func missingBackends(needs map[string]int, replacement serverapi.Status) []string {
	var missing []string
	for _, name := range slices.Sorted(maps.Keys(needs)) {
		if !replacement.HasBackend(name) {
			missing = append(missing, name)
		}
	}
	return missing
}

// backendNeeds counts, by backend, the live sessions that may run on it. A
// Claude Code sign-in in progress needs Claude Code too, with no session.
func (s *appServer) backendNeeds() map[string]int {
	s.mu.Lock()
	live := slices.Collect(maps.Values(s.sessions))
	s.mu.Unlock()
	needs := map[string]int{}
	for _, ls := range live {
		for _, name := range ls.backendsNeeded() {
			needs[name]++
		}
	}
	if _, counted := needs[backendClaudeCode]; !counted && s.claudeLogins.running() {
		needs[backendClaudeCode] = 0
	}
	if _, counted := needs[backendACP]; !counted && s.antigravityLogins.running() {
		needs[backendACP] = 0
	}
	return needs
}

// A background task can resume on a different backend from its parent's.
func (ls *liveSession) backendsNeeded() []string {
	a := ls.agent
	names := []string{backends.ForModel(a.Model()).Name(), backends.ForModel(a.nextModel()).Name()}
	a.subagentsMu.Lock()
	for id := range a.backgroundRuns {
		if child := a.subagents[id]; child != nil {
			names = append(names, backends.ForModel(child.Model()).Name())
		}
	}
	a.subagentsMu.Unlock()
	a.headerMu.Lock()
	if a.session != nil && a.session.hasClaudeRuntime() {
		names = append(names, backendClaudeCode)
	}
	a.headerMu.Unlock()
	slices.Sort(names)
	return slices.Compact(names)
}

// replacementBackends asks the pw at exe which backends it was built with,
// giving it as long to answer as it would get to start. A pw that predates the
// question exits without a list, and is judged by the rule for a daemon whose
// status predates the list, as one with Claude accounts.
func replacementBackends(ctx context.Context, exe string) (serverapi.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, handoffReadyTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, daemonBackendsArgs()...)
	// A child left holding its output would otherwise hold up the daemon's shutdown, which waits for this.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return serverapi.Status{}, fmt.Errorf("%s did not answer: %w", exe, ctx.Err())
	}
	if _, exited := errors.AsType[*exec.ExitError](err); err != nil && !exited {
		return serverapi.Status{}, err
	}
	status := serverapi.Status{ClaudeAccounts: true}
	if err == nil {
		_ = json.Unmarshal(out, &status.Backends)
	}
	return status, nil
}

// handOver starts the successor on the daemon socket, stops accepting there,
// and drains this daemon's sessions into it.
func (s *appServer) handOver(ctx context.Context, server *socketServer, main *mainListener, next successor) error {
	peerPath, err := peerSocketPath(os.Getpid())
	if err != nil {
		return err
	}
	// No live process shares this pid, so a file there is a dead daemon's.
	_ = os.Remove(peerPath)
	peer, err := listenOwnerOnly(ctx, peerPath)
	if err != nil {
		return err
	}
	ln, aliases := main.current()
	sockets := append([]net.Listener{ln.Listener}, aliases...)
	// Once the successor holds a copy of a socket, closing this daemon's,
	// whatever ends it, must not unlink the path the successor serves. A
	// client reading this daemon as outdated meanwhile would try to replace it.
	unlinkOnClose(sockets, false)
	exited, err := next.start(ctx, ln.Listener, aliases)
	if err != nil {
		unlinkOnClose(sockets, true)
		_ = peer.Close()
		return err
	}
	// Closed before the handoff starts forwarding, so nothing forwarded to the
	// socket can be accepted back here.
	ln.handedOver.Store(true)
	for _, socket := range sockets {
		_ = socket.Close()
	}
	select {
	case <-ctx.Done():
		// A stop that landed while the successor started was meant for this
		// machine's daemon, which the successor now is.
		_ = peer.Close()
		stopDaemonAt(context.WithoutCancel(ctx), main.socket)
		return nil
	default:
	}
	// Asked once this daemon no longer accepts on the socket, so only the successor answers.
	h := &daemonHandoff{mainSocket: main.socket, keepsTaskWaits: !successorTakesTaskWaits(ctx, main.socket), keepsCommands: !successorTakesCommands(ctx, main.socket)}
	s.handoff.Store(h)
	s.tunnel.nudge(false)
	server.start(peer, nil)
	go s.drainForHandoff(ctx, h)
	go func() {
		err := <-exited
		if h.complete.Load() || ctx.Err() != nil || socketAccepting(ctx, main.socket) {
			return
		}
		next.lost(err)
		if main.relisten(ctx) == nil {
			s.handoff.Store(nil)
			s.handingOver.Store(false)
			s.tunnel.nudge(false)
			_ = peer.Close()
			s.mu.Lock()
			live := slices.Collect(maps.Values(s.sessions))
			s.mu.Unlock()
			for _, ls := range live {
				ls.keepLimitWait()
			}
		}
	}()
	return nil
}

// lockWhenFree takes the socket lock once the daemon that handed over to this
// one lets go of it, so `daemon stop` keeps waiting out this daemon's teardown.
// The returned func releases it, or stops waiting for it.
func lockWhenFree(ctx context.Context, socketPath string) func() {
	// Not ctx itself: the lock has to outlast the shutdown that cancels it.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	var unlock func()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if held, err := appdirs.ProbeFileLock(socketPath); err == nil && !held {
				if acquired, err := appdirs.AcquireFileLockContext(ctx, socketPath); err == nil {
					unlock = acquired
					return
				}
			}
			select {
			case <-ctx.Done():
			case <-time.After(lockPollInterval):
			}
		}
	}()
	return func() {
		cancel()
		<-done
		if unlock != nil {
			unlock()
		}
	}
}
