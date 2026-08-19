package code

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The lease is the whole single-writer invariant, so a live holder must refuse
// a second one whichever process it is: the daemon hosting a session and a
// `pw code` run resuming the same id would otherwise interleave two
// conversations in one transcript.
func TestSecondHolderIsRefusedWhileTheFirstHeartbeats(t *testing.T) {
	setTestHome(t)
	id := "20240101-000000-abab"

	keeper, err := newSessionLeaseKeeper(id)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	go keeper.run(ctx)
	t.Cleanup(func() { stop(); keeper.release() })

	// Another process's fresh lease stands in for the daemon's.
	writeLeaseFile(t, id, SessionLease{
		Host: "other-node", Pid: 4242,
		AcquiredAt: time.Now(), HeartbeatAt: time.Now(),
	})
	if _, err := AcquireSessionLease(id); !errors.Is(err, ErrSessionLeaseHeld) {
		t.Fatalf("a live foreign lease must refuse a second holder, got %v", err)
	}
}

// A run can change sessions at runtime (/clear, the resume picker). The claim
// has to move with it: pinned to the launch id it locks a session nobody is
// using against the daemon, while the session actually being written to carries
// no claim at all.
func TestSessionLeaseKeeperFollowsSessionSwitches(t *testing.T) {
	setTestHome(t)
	first, second := "20240101-000000-0001", "20240101-000000-0002"

	keeper, err := newSessionLeaseKeeper(first)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(keeper.release)

	if err := keeper.switchTo(second); err != nil {
		t.Fatalf("switching to a free session: %v", err)
	}
	if _, ok := ReadSessionLease(first); ok {
		t.Error("the abandoned session's lease should be released, not stranded")
	}
	if _, ok := ReadSessionLease(second); !ok {
		t.Error("the newly opened session should be claimed")
	}

	// A session live in another process refuses the switch, and the run keeps
	// the claim it already had rather than ending up holding nothing.
	third := "20240101-000000-0003"
	writeLeaseFile(t, third, SessionLease{
		Host: "other-node", Pid: 4242,
		AcquiredAt: time.Now(), HeartbeatAt: time.Now(),
	})
	if err := keeper.switchTo(third); !errors.Is(err, ErrSessionLeaseHeld) {
		t.Fatalf("switching to a session live elsewhere: err = %v, want ErrSessionLeaseHeld", err)
	}
	if _, ok := ReadSessionLease(second); !ok {
		t.Error("a refused switch must leave the current claim in place")
	}
}

// Two acquirers racing the same stale lease must not both take it over: the
// exclusive claim gate lets exactly one win, and the loser refuses.
func TestAcquireSessionLeaseRaceExactlyOneWins(t *testing.T) {
	setTestHome(t)
	id := "20240101-000000-race"
	writeLeaseFile(t, id, SessionLease{
		Host: "dead-node", Pid: 4242,
		AcquiredAt: time.Now().Add(-time.Hour), HeartbeatAt: time.Now().Add(-time.Hour),
	})

	const n = 8
	release := make(chan struct{})
	// The sole winner of the O_CREATE|O_EXCL claim blocks here holding it, so
	// every other acquirer contends against a held claim and refuses.
	leaseClaimTestHook = func() { <-release }
	t.Cleanup(func() { leaseClaimTestHook = nil })

	results := make([]error, n)
	held := make([]*HeldSessionLease, n)
	done := make(chan struct{}, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			held[i], results[i] = AcquireSessionLease(id)
			done <- struct{}{}
		}(i)
	}
	close(start)
	// Every loser refuses at the claim gate and finishes; only the winner is
	// blocked in the hook. Wait for all losers, then let the winner proceed.
	for range n - 1 {
		<-done
	}
	close(release)
	<-done
	wg.Wait()

	wins := 0
	for i, err := range results {
		switch {
		case err == nil:
			wins++
			held[i].Release()
		case errors.Is(err, ErrSessionLeaseHeld):
		default:
			t.Errorf("loser %d error = %v, want ErrSessionLeaseHeld", i, err)
		}
	}
	if wins != 1 {
		t.Fatalf("winners = %d, want exactly 1", wins)
	}
}

// A takeover claim held by another acquirer refuses a concurrent takeover.
func TestAcquireSessionLeaseRefusedWhileClaimHeld(t *testing.T) {
	setTestHome(t)
	id := "20240101-000000-claim"
	writeLeaseFile(t, id, SessionLease{
		Host: "dead-node", Pid: 4242,
		AcquiredAt: time.Now().Add(-time.Hour), HeartbeatAt: time.Now().Add(-time.Hour),
	})
	path, err := leaseFilePath(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".claim", nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := AcquireSessionLease(id); !errors.Is(err, ErrSessionLeaseHeld) {
		t.Fatalf("acquire while a fresh takeover claim is held: err = %v, want ErrSessionLeaseHeld", err)
	}
}

// A takeover claim left by a crashed acquirer is reclaimed once stale, so the
// lease never wedges behind it.
func TestAcquireSessionLeaseReclaimsStaleClaim(t *testing.T) {
	setTestHome(t)
	id := "20240101-000000-staleclaim"
	writeLeaseFile(t, id, SessionLease{
		Host: "dead-node", Pid: 4242,
		AcquiredAt: time.Now().Add(-time.Hour), HeartbeatAt: time.Now().Add(-time.Hour),
	})
	path, err := leaseFilePath(id)
	if err != nil {
		t.Fatal(err)
	}
	claim := path + ".claim"
	if err := os.WriteFile(claim, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * leaseClaimStale)
	if err := os.Chtimes(claim, old, old); err != nil {
		t.Fatal(err)
	}

	held, err := AcquireSessionLease(id)
	if err != nil {
		t.Fatalf("acquire over a stale claim: %v", err)
	}
	defer held.Release()
	if _, err := os.Stat(claim); !os.IsNotExist(err) {
		t.Errorf("the stale claim file should have been removed, stat err = %v", err)
	}
}

// A session switch must be refused rather than release the old lease while a
// detached child is still writing the outgoing transcript: the new claim is
// given back and the old session and lease stay intact.
func TestMoveSessionClaimRefusesWhenChildNeverSettles(t *testing.T) {
	setTestHome(t)
	prev := dropSettleWait
	dropSettleWait = 50 * time.Millisecond
	t.Cleanup(func() { dropSettleWait = prev })

	oldId, newId := "20240101-000000-oldx", "20240101-000000-newx"
	keeper, err := newSessionLeaseKeeper(oldId)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(keeper.release)

	a := NewAgent(AgentConfig{Workspace: t.TempDir()})
	a.claimSession = keeper.beginSwitch
	child := NewAgent(AgentConfig{Workspace: t.TempDir()})
	child.turnDone = make(chan struct{}) // never closed: the child never settles
	a.subagents = map[string]*Agent{"task-1": child}

	if err := a.moveSessionClaim(t.Context(), newId, true); !errors.Is(err, errSwitchWritersBusy) {
		t.Fatalf("moveSessionClaim with an unsettled child: err = %v, want errSwitchWritersBusy", err)
	}
	if _, ok := ReadSessionLease(oldId); !ok {
		t.Error("the old session's lease must be kept when the switch is refused")
	}
	if _, ok := ReadSessionLease(newId); ok {
		t.Error("the aborted switch must give back the new session's claim")
	}
}

func writeLeaseFile(t *testing.T, sessionId string, lease SessionLease) {
	t.Helper()
	dir, err := SessionDir()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(lease)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sessionId+".lease"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Every run leases its session before writing anything, so one killed outright
// strands a lease with no transcript. Nothing else reclaims it, and retention
// is off by default, so the store fills with files every listing reads.
func TestOrphanLeasesAreReclaimedWithRetentionOff(t *testing.T) {
	setTestHome(t)
	seedSession(t, "20240101-000000-keep", "still here")
	writeLeaseFile(t, "20240101-000000-keep", SessionLease{
		Host: "dead-node", Pid: 4242,
		AcquiredAt: time.Now().Add(-time.Hour), HeartbeatAt: time.Now().Add(-time.Hour),
	})
	writeLeaseFile(t, "20240101-000000-gone", SessionLease{
		Host: "dead-node", Pid: 4243,
		AcquiredAt: time.Now().Add(-time.Hour), HeartbeatAt: time.Now().Add(-time.Hour),
	})
	live, err := AcquireSessionLease("20240101-000000-live")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Release()

	CleanupOldSessions(0, "")

	if _, ok := ReadSessionLease("20240101-000000-gone"); ok {
		t.Error("a stale lease with no transcript should have been reclaimed")
	}
	if _, ok := ReadSessionLease("20240101-000000-keep"); !ok {
		t.Error("a lease whose transcript still exists must be left alone")
	}
	if _, ok := ReadSessionLease("20240101-000000-live"); !ok {
		t.Error("a live holder's lease must survive even before its first write")
	}
}

func TestAcquireSessionLeaseLifecycle(t *testing.T) {
	setTestHome(t)

	held, err := AcquireSessionLease("20240101-000000-abcd")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	lease, ok := ReadSessionLease("20240101-000000-abcd")
	if !ok {
		t.Fatal("lease file should exist after acquire")
	}
	if lease.Pid != os.Getpid() {
		t.Errorf("lease pid = %d, want %d", lease.Pid, os.Getpid())
	}

	before := lease.HeartbeatAt
	time.Sleep(2 * time.Millisecond)
	if err := held.Renew(); err != nil {
		t.Fatalf("renew: %v", err)
	}
	lease, _ = ReadSessionLease("20240101-000000-abcd")
	if !lease.HeartbeatAt.After(before) {
		t.Error("renew should advance the heartbeat")
	}

	held.Release()
	if _, ok := ReadSessionLease("20240101-000000-abcd"); ok {
		t.Error("release should remove the lease file")
	}
}

// A fresh lease from another host must refuse acquisition; heartbeat expiry
// must allow takeover.
func TestAcquireSessionLeaseRemoteHolder(t *testing.T) {
	setTestHome(t)

	writeLeaseFile(t, "20240101-000000-ef01", SessionLease{
		Host: "other-node", Pid: 12345,
		AcquiredAt: time.Now(), HeartbeatAt: time.Now(),
	})
	if _, err := AcquireSessionLease("20240101-000000-ef01"); !errors.Is(err, ErrSessionLeaseHeld) {
		t.Fatalf("acquire against live remote lease: err = %v, want ErrSessionLeaseHeld", err)
	}

	writeLeaseFile(t, "20240101-000000-ef01", SessionLease{
		Host: "other-node", Pid: 12345,
		AcquiredAt: time.Now().Add(-time.Hour), HeartbeatAt: time.Now().Add(-time.Hour),
	})
	held, err := AcquireSessionLease("20240101-000000-ef01")
	if err != nil {
		t.Fatalf("takeover of stale lease: %v", err)
	}
	held.Release()
}

// A lease held by a dead process on this host is immediately stale, even with
// a fresh heartbeat timestamp (e.g. the machine crashed and the clock is off).
func TestAcquireSessionLeaseDeadLocalPid(t *testing.T) {
	setTestHome(t)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}

	// Spawn-and-reap gives a PID that existed but is now certainly dead; the
	// probe resolves through PATH so it runs on macOS too.
	deadPid := func() int {
		probe := exec.CommandContext(t.Context(), "true")
		if err := probe.Start(); err != nil {
			t.Skipf("cannot spawn probe process: %v", err)
		}
		pid := probe.Process.Pid
		_ = probe.Wait()
		return pid
	}()

	writeLeaseFile(t, "20240101-000000-dead", SessionLease{
		Host: host, Pid: deadPid,
		AcquiredAt: time.Now(), HeartbeatAt: time.Now(),
	})
	held, err := AcquireSessionLease("20240101-000000-dead")
	if err != nil {
		t.Fatalf("takeover of dead-pid lease: %v", err)
	}
	held.Release()
}

func TestRenewDetectsTakeover(t *testing.T) {
	setTestHome(t)

	held, err := AcquireSessionLease("20240101-000000-1234")
	if err != nil {
		t.Fatal(err)
	}
	writeLeaseFile(t, "20240101-000000-1234", SessionLease{
		Host: "usurper", Pid: 999,
		AcquiredAt: time.Now(), HeartbeatAt: time.Now(),
	})
	if err := held.Renew(); !errors.Is(err, ErrSessionLeaseHeld) {
		t.Fatalf("renew after takeover: err = %v, want ErrSessionLeaseHeld", err)
	}

	// Release must not remove the usurper's lease.
	held.Release()
	if lease, ok := ReadSessionLease("20240101-000000-1234"); !ok || lease.Host != "usurper" {
		t.Error("release by a displaced holder must leave the new holder's lease intact")
	}
}

// Evicting a session and re-adopting it leaves two holders carrying this host
// and pid. The released one must not delete the live one's lease, or the
// session runs unclaimed until its next heartbeat and another host may adopt it.
func TestReleaseAfterSameProcessReacquireLeavesLease(t *testing.T) {
	setTestHome(t)

	first, err := AcquireSessionLease("20240101-000000-9abc")
	if err != nil {
		t.Fatal(err)
	}
	second, err := AcquireSessionLease("20240101-000000-9abc")
	if err != nil {
		t.Fatalf("re-adopting a session this process already held: %v", err)
	}

	first.Release()
	lease, ok := ReadSessionLease("20240101-000000-9abc")
	if !ok {
		t.Fatal("a superseded holder's release deleted the live holder's lease")
	}
	if lease.Token != second.token {
		t.Errorf("lease token = %q, want the re-acquiring holder's %q", lease.Token, second.token)
	}

	// The superseded holder must stop heartbeating rather than report a takeover,
	// which the daemon answers by tearing the session down.
	if err := first.Renew(); !errors.Is(err, errLeaseReleased) {
		t.Fatalf("renew by a superseded in-process holder: err = %v, want errLeaseReleased", err)
	}
	second.Release()
	if _, ok := ReadSessionLease("20240101-000000-9abc"); ok {
		t.Error("the live holder's release should remove the lease")
	}
}

// A heartbeat that races shutdown must not recreate the file Release removed:
// the resurrected lease has no renewer and would mark the session live
// elsewhere until it aged out.
func TestRenewAfterReleaseDoesNotResurrect(t *testing.T) {
	setTestHome(t)

	held, err := AcquireSessionLease("20240101-000000-5678")
	if err != nil {
		t.Fatal(err)
	}
	held.Release()
	if err := held.Renew(); !errors.Is(err, errLeaseReleased) {
		t.Fatalf("renew after release: err = %v, want errLeaseReleased", err)
	}
	if _, ok := ReadSessionLease("20240101-000000-5678"); ok {
		t.Error("renew after release recreated the lease file")
	}
}
