package code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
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
	Host string `json:"host"`
	Pid  int    `json:"pid"`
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

// processId marks leases written by this process; see SessionLease.Proc.
var processId = randomHex(8)

var (
	// ErrSessionLeaseHeld reports that another live process owns the session.
	ErrSessionLeaseHeld = errors.New("session is live in another process")
	// errLeaseReleased reports a renew attempted after Release, which must never
	// recreate the file the releasing session just removed.
	errLeaseReleased = errors.New("session lease already released")
)

// staleFor reports whether the lease can be taken over: its heartbeat expired,
// or it was held by a process on this host that no longer exists. host is
// resolved by the caller so one checking many leases doesn't re-syscall for
// each.
func (l *SessionLease) staleFor(host string) bool {
	if time.Since(l.HeartbeatAt) > leaseStaleAfter {
		return true
	}
	return host != "" && host == l.Host && !pidAlive(l.Pid)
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
	host, err := os.Hostname()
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
	dir, err := SessionDir()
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
	host      string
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
	host, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("get hostname: %w", err)
	}
	pid := os.Getpid()

	if err := refuseIfLiveHolder(path, host); err != nil {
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
	if err := refuseIfLiveHolder(path, host); err != nil {
		return nil, err
	}

	h := &HeldSessionLease{sessionId: sessionId, path: path, host: host, pid: pid, token: randomHex(8), acquired: time.Now()}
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
		if current != nil && !current.staleFor(host) {
			return nil, fmt.Errorf("%w: held by %s (pid %d)", ErrSessionLeaseHeld, current.Host, current.Pid)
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
func refuseIfLiveHolder(path, host string) error {
	existing, err := readLeaseFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read session lease: %w", err)
	}
	if existing != nil && !existing.sameProcess() && !existing.staleFor(host) {
		return fmt.Errorf("%w: held by %s (pid %d, heartbeat %s)",
			ErrSessionLeaseHeld, existing.Host, existing.Pid, existing.HeartbeatAt.Format(time.RFC3339))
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
			return nil, fmt.Errorf("%w: a takeover is in progress", ErrSessionLeaseHeld)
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
		if !current.staleFor(h.host) {
			return fmt.Errorf("%w: taken over by %s (pid %d)", ErrSessionLeaseHeld, current.Host, current.Pid)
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

// sessionLeaseKeeper holds the single-writer claim for whichever session a run
// currently has open. A run can change sessions at runtime (/clear, the resume
// picker), so the claim has to move with it: left pinned to the launch id it
// would keep a session nobody is using locked against the daemon, while the
// session actually being written carried no claim at all.
type sessionLeaseKeeper struct {
	mu     sync.Mutex
	held   *HeldSessionLease
	closed bool
}

func newSessionLeaseKeeper(id string) (*sessionLeaseKeeper, error) {
	held, err := AcquireSessionLease(id)
	if err != nil {
		return nil, err
	}
	return &sessionLeaseKeeper{held: held}, nil
}

// beginSwitch claims the target session while keeping the current claim, so
// the caller can wind down writers that still append under the old id —
// detached children whose transcript path was fixed at spawn — before commit
// releases it. abort gives the new claim back and keeps the current one, for a
// caller that cannot safely finish the switch (a writer never settled). A
// refusal (the target is live elsewhere, or the store is unwritable) leaves the
// current claim, and everything it covers, untouched.
func (k *sessionLeaseKeeper) beginSwitch(id string) (commit, abort func(), err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.held != nil && k.held.sessionId == id {
		return func() {}, func() {}, nil
	}
	next, err := AcquireSessionLease(id)
	if err != nil {
		return nil, nil, err
	}
	commit = func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		// A quit racing the switch can release the keeper before this commit runs;
		// re-arming it here would strand next's lease file until it went stale.
		if k.closed {
			next.Release()
			return
		}
		if k.held != nil {
			k.held.Release()
		}
		k.held = next
	}
	abort = func() { next.Release() }
	return commit, abort, nil
}

// switchTo moves the claim to another session, keeping the old one when the new
// session is already live elsewhere so the caller can refuse the switch.
func (k *sessionLeaseKeeper) switchTo(id string) error {
	commit, _, err := k.beginSwitch(id)
	if err != nil {
		return err
	}
	commit()
	return nil
}

func (k *sessionLeaseKeeper) release() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.closed = true
	if k.held != nil {
		k.held.Release()
		k.held = nil
	}
}

// run heartbeats whichever session the run currently holds. A write that merely
// failed is retried: giving up on the first blip would let another host adopt
// the session this run is still writing.
func (k *sessionLeaseKeeper) run(ctx context.Context) {
	ticker := time.NewTicker(LeaseHeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			k.mu.Lock()
			held := k.held
			k.mu.Unlock()
			if held == nil {
				continue
			}
			// A released holder is this run having moved to another session, which
			// the next tick picks up. A takeover means this acquisition is gone, so
			// drop it and keep looping: the run can still switch sessions (/clear,
			// the resume picker), and a keeper that returned here would leave every
			// later claim unheartbeated until it went stale under the session this
			// run is actively writing.
			if err := held.Renew(); errors.Is(err, ErrSessionLeaseHeld) {
				k.mu.Lock()
				if k.held == held {
					k.held = nil
				}
				k.mu.Unlock()
			}
		}
	}
}

// write replaces the lease file atomically so cross-host readers never see a
// torn record on a shared filesystem.
func (h *HeldSessionLease) write() error {
	lease := SessionLease{Host: h.host, Pid: h.pid, Proc: processId, Token: h.token, AcquiredAt: h.acquired, HeartbeatAt: time.Now()}
	data, err := json.Marshal(lease)
	if err != nil {
		return fmt.Errorf("marshal lease: %w", err)
	}
	if err := writeFileAtomic(h.path, data, 0o600); err != nil {
		return fmt.Errorf("publish lease: %w", err)
	}
	return nil
}
