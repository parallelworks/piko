package piko

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/atomicfile"
	"github.com/parallelworks/piko/internal/hostkey"
	"github.com/parallelworks/piko/internal/process"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/problems"
)

// Session stores can be shared across hosts (cluster home directories), so a
// lease file next to the transcript records which host/process currently runs
// a session live. At most one holder writes the transcript; a stale lease
// (dead process, expired heartbeat) is taken over rather than respected.
const (
	// LeaseHeartbeatInterval is how often a holder should call Renew.
	LeaseHeartbeatInterval = 20 * time.Second
	// leaseStaleAfter tolerates several missed heartbeats before takeover, so
	// a slow shared filesystem doesn't cause two hosts to run one session.
	//
	// Freshness compares the reader's clock against the timestamp the writer
	// embedded, so hosts sharing a store must agree on the time to within this
	// window. NTP gives milliseconds on any cluster, but a node drifting past
	// two minutes would read live leases as stale and take them over. If that
	// ever shows up, key freshness on the lease file's mtime instead: every host
	// reads that from the one filesystem clock rather than its own.
	leaseStaleAfter = 2 * time.Minute
)

// SessionLease is the on-disk claim of live ownership of a session.
type SessionLease struct {
	// Host is the holder's hostname, for people to read; Machine is what says
	// whether the holder runs here. Leases from older builds have no Machine.
	Host    string `json:"host"`
	Machine string `json:"machine,omitempty"`
	Pid     int    `json:"pid"`
	// Proc identifies the writing process beyond host+pid, which collide across
	// PID namespaces sharing one store: a container's low pid can match another
	// host's, and misreading a foreign holder as "this process" bypasses the
	// freshness check on acquire.
	Proc string `json:"proc,omitempty"`
	// Token distinguishes successive holders inside one process: a daemon that
	// evicts a session and re-adopts it holds two leases with the same host and
	// pid, and the released one must not delete the live one's file.
	Token       string    `json:"token,omitempty"`
	AcquiredAt  time.Time `json:"acquired_at"`
	HeartbeatAt time.Time `json:"heartbeat_at"`
}

const msgLeaseHeld = "session is live in another process"

// leaseHeld says who holds the session; ErrSessionLeaseHeld matches it.
func leaseHeld(format string, args ...any) error {
	return problems.LiveElsewhere.Newf(msgLeaseHeld+": "+format, args...).WithCause(ErrSessionLeaseHeld)
}

// processId marks leases written by this process; see SessionLease.Proc.
var processId = textutil.RandomHex(8)

var (
	// ErrSessionLeaseHeld reports that another live process owns the session.
	ErrSessionLeaseHeld = errors.New(msgLeaseHeld)
	// errLeaseReleased reports a renew attempted after Release, which must never
	// recreate the file the releasing session just removed.
	errLeaseReleased = errors.New("session lease already released")
)

// stale reports whether the lease can be taken over: its heartbeat expired,
// or it was held by a process on this machine that no longer exists.
func (l *SessionLease) stale() bool {
	if time.Since(l.HeartbeatAt) > leaseStaleAfter {
		return true
	}
	return l.local() && !process.Alive(l.Pid)
}

// local reports whether the holder runs on this machine, where its pid means
// something.
func (l *SessionLease) local() bool {
	if l.Machine != "" {
		return l.Machine == hostkey.Current()
	}
	host, err := hostkey.Hostname()
	return err == nil && host != "" && l.Host == host
}

func (l *SessionLease) ownedBy(host string, pid int) bool {
	return l.Host == host && l.Pid == pid
}

// sameProcess reports whether this process wrote the lease. The process token
// decides when present; host+pid is the fallback for leases written by builds
// that did not record one.
func (l *SessionLease) sameProcess() bool {
	if l.Proc != "" {
		return l.Proc == processId
	}
	host, err := hostkey.Hostname()
	if err != nil {
		return false
	}
	return l.ownedBy(host, os.Getpid())
}

// heldBy narrows sameProcess to one specific acquisition, so a superseded
// holder recognizes that the file on disk is no longer its own.
func (l *SessionLease) heldBy(h *HeldSessionLease) bool {
	return l.sameProcess() && l.Token == h.token
}

func leaseFilePath(sessionId string) (string, error) {
	dir, err := statedirs.Sessions()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, sessionId+".lease"), nil
}

// ReadSessionLease returns the current lease for a session, if any.
func ReadSessionLease(sessionId string) (*SessionLease, bool) {
	path, err := leaseFilePath(sessionId)
	if err != nil {
		return nil, false
	}
	lease, err := readLeaseFile(path)
	if err != nil {
		return nil, false
	}
	return lease, true
}

// leaseHeldElsewhere reports whether another process may be running the session, as one on another machine that shares this home can, whose file locks not every shared disk shows here.
func leaseHeldElsewhere(sessionId string) bool {
	path, err := leaseFilePath(sessionId)
	if err != nil {
		return true
	}
	lease, err := readLeaseFile(path)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	return !lease.stale() && !lease.sameProcess()
}

// readLeaseFile parses the lease at path. A missing file reports
// fs.ErrNotExist; any other read error means the holder cannot be determined,
// which callers must not read as "no holder" — a transient blip on the shared
// home would otherwise license a takeover of a live session. A corrupt record
// reads as absent, since failing closed on one would block takeover forever
// with nothing left to heartbeat it away.
func readLeaseFile(path string) (*SessionLease, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var lease SessionLease
	if err := json.Unmarshal(data, &lease); err != nil {
		return nil, fs.ErrNotExist
	}
	return &lease, nil
}

// leasesIn reads the leases among an already-listed directory, so a caller
// holding the entries doesn't pay a second scan of the store. An unreadable
// lease is reported as a fresh anonymous hold: the sweeps this map guards must
// treat "cannot determine the holder" as held, not absent.
func leasesIn(dir string, entries []os.DirEntry) map[string]*SessionLease {
	out := make(map[string]*SessionLease)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".lease") {
			continue
		}
		lease, err := readLeaseFile(filepath.Join(dir, e.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			lease = &SessionLease{HeartbeatAt: time.Now()}
		}
		out[strings.TrimSuffix(e.Name(), ".lease")] = lease
	}
	return out
}

// HeldSessionLease is a lease this process acquired; the holder must Renew
// within LeaseHeartbeatInterval and Release when the session goes idle.
type HeldSessionLease struct {
	sessionId string
	path      string
	pid       int
	token     string
	acquired  time.Time

	mu       sync.Mutex
	released bool
}

// AcquireSessionLease claims live ownership of a session, taking over a stale
// lease. Returns ErrSessionLeaseHeld (with holder details) when another live
// process owns it.
func AcquireSessionLease(sessionId string) (*HeldSessionLease, error) {
	path, err := leaseFilePath(sessionId)
	if err != nil {
		return nil, err
	}
	pid := os.Getpid()

	if err := refuseIfLiveHolder(path); err != nil {
		return nil, err
	}
	if err := appdirs.EnsureParent(path); err != nil {
		return nil, err
	}

	// A rename publishes the lease atomically but not exclusively, so two hosts
	// racing the same stale lease could both take it over. The takeover runs
	// under an O_CREATE|O_EXCL claim file held for the whole acquire: a concurrent
	// acquirer sees the claim and refuses, so exactly one wins. Same-process
	// re-acquisition (the daemon evicting then re-adopting) is serial, so the
	// claim is free by the time the second one runs.
	releaseClaim, err := acquireLeaseClaim(path)
	if err != nil {
		return nil, err
	}
	defer releaseClaim()
	if leaseClaimTestHook != nil {
		leaseClaimTestHook()
	}

	// Re-read under the claim: the holder may have come back, or the loser of an
	// earlier race already refreshed the lease, since the first read was unguarded.
	if err := refuseIfLiveHolder(path); err != nil {
		return nil, err
	}

	h := &HeldSessionLease{sessionId: sessionId, path: path, pid: pid, token: textutil.RandomHex(8), acquired: time.Now()}
	if err := h.write(); err != nil {
		return nil, err
	}
	// Read-back as defense in depth: the claim already serializes takeovers, but a
	// torn write or a foreign process ignoring the gate is still caught. The
	// read-back compares the token, not host+pid: two acquisitions inside one
	// process (the daemon evicting and re-adopting) would otherwise each read the
	// other's lease as its own and both believe they hold it.
	current, err := readLeaseFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read session lease back: %w", err)
	}
	if current == nil || !current.heldBy(h) {
		if current != nil && !current.stale() {
			return nil, leaseHeld("held by %s (pid %d)", current.Host, current.Pid)
		}
		if err := h.write(); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// refuseIfLiveHolder reads the lease and returns ErrSessionLeaseHeld when
// another live process owns it; a stale lease or one this process wrote is
// takeover-eligible and returns nil.
func refuseIfLiveHolder(path string) error {
	existing, err := readLeaseFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read session lease: %w", err)
	}
	if existing != nil && !existing.sameProcess() && !existing.stale() {
		return leaseHeld("held by %s (pid %d, heartbeat %s)", existing.Host, existing.Pid, existing.HeartbeatAt.Format(time.RFC3339))
	}
	return nil
}

// leaseClaimStale is how long a takeover claim may sit before an acquirer
// treats its creator as crashed and reclaims it.
const leaseClaimStale = 10 * time.Second

// leaseClaimTestHook runs while an acquirer holds the takeover claim, before it
// writes the lease; tests set it to make the takeover race deterministic.
var leaseClaimTestHook func()

// acquireLeaseClaim takes the exclusive takeover gate for a lease. Only one
// caller holds <path>.claim at a time (O_CREATE|O_EXCL); a concurrent acquirer
// gets ErrSessionLeaseHeld. A claim left by a crashed acquirer is reclaimed once
// it is older than leaseClaimStale so the lease can never wedge behind it.
func acquireLeaseClaim(leasePath string) (release func(), err error) {
	claimPath := leasePath + ".claim"
	f, err := os.OpenFile(claimPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		if info, statErr := os.Stat(claimPath); statErr == nil && time.Since(info.ModTime()) > leaseClaimStale {
			_ = os.Remove(claimPath)
			f, err = os.OpenFile(claimPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		}
	}
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, leaseHeld("a takeover is in progress")
		}
		return nil, fmt.Errorf("claim session lease: %w", err)
	}
	_ = f.Close()
	return func() { _ = os.Remove(claimPath) }, nil
}

// Renew refreshes the heartbeat; it fails if the lease was taken over, and
// refuses once released so a heartbeat racing shutdown can't resurrect the file.
func (h *HeldSessionLease) Renew() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		return errLeaseReleased
	}
	// A read that merely failed must not skip the takeover check and republish
	// this holder's record over whoever owns the file now; report it and let
	// the caller's next heartbeat retry.
	current, err := readLeaseFile(h.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read session lease: %w", err)
	}
	if current != nil && !current.heldBy(h) {
		// A newer holder in this same process superseded us (evict then re-adopt).
		// Stop heartbeating without reporting a takeover, which would tear the
		// live session down.
		if current.sameProcess() {
			h.released = true
			return errLeaseReleased
		}
		if !current.stale() {
			return leaseHeld("taken over by %s (pid %d)", current.Host, current.Pid)
		}
	}
	return h.write()
}

// Release removes the lease only while this exact acquisition still owns it.
func (h *HeldSessionLease) Release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.released = true
	if current, err := readLeaseFile(h.path); err == nil && current.heldBy(h) {
		_ = os.Remove(h.path)
	}
}

// write replaces the lease file atomically so cross-host readers never see a
// torn record on a shared filesystem.
func (h *HeldSessionLease) write() error {
	// The hostname is read on every write, so a renamed machine shows its new
	// name within a heartbeat.
	lease := SessionLease{Host: currentHostname(), Machine: hostkey.Current(), Pid: h.pid, Proc: processId, Token: h.token, AcquiredAt: h.acquired, HeartbeatAt: time.Now()}
	data, err := json.Marshal(lease)
	if err != nil {
		return fmt.Errorf("marshal lease: %w", err)
	}
	if err := atomicfile.WriteFile(h.path, data, 0o600); err != nil {
		return fmt.Errorf("publish lease: %w", err)
	}
	return nil
}
