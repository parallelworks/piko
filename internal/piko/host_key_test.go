package piko

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/env"
)

// setMachine gives the test's machine a key and a hostname. The key holds
// still when renameHost changes the hostname, as a running daemon's does.
func setMachine(t *testing.T, key, host string) {
	t.Helper()
	prevKey, prevHostname := hostKey, hostname
	hostKey = func() string { return key }
	hostname = func() (string, error) { return host, nil }
	t.Cleanup(func() { hostKey, hostname = prevKey, prevHostname })
}

// renameHost changes the hostname, as macOS does when a Mac with no HostName
// set joins another network.
func renameHost(t *testing.T, host string) {
	t.Helper()
	prev := hostname
	hostname = func() (string, error) { return host, nil }
	t.Cleanup(func() { hostname = prev })
}

func TestDaemonHostKeyIsConsumedOnce(t *testing.T) {
	const child = "PIKO_TEST_DAEMON_HOST_KEY"
	const predecessor = "predecessor-0123456789ab"
	const checked = "daemon host key assertions completed"
	if wantInherited, childProcess := os.LookupEnv(child); childProcess {
		if inherited, set := os.LookupEnv(env.DaemonHostKey); !set || inherited != wantInherited {
			t.Fatalf("inherited key = %q (set: %t), want %q", inherited, set, wantInherited)
		}
		key := hostKey()
		if wantInherited == predecessor && key != predecessor {
			t.Fatalf("hostKey() = %q, want inherited key %q", key, predecessor)
		}
		if wantInherited != predecessor && key == wantInherited {
			t.Fatalf("hostKey() accepted invalid inherited key %q", wantInherited)
		}
		if _, set := os.LookupEnv(env.DaemonHostKey); set {
			t.Fatal("the inherited key stayed in the environment for the daemon's subprocesses")
		}
		next := "another-key"
		if next == key {
			next = predecessor
		}
		t.Setenv(env.DaemonHostKey, next)
		if got := hostKey(); got != key {
			t.Fatalf("after changing the environment hostKey() = %q, want its original value %q", got, key)
		}
		_, _ = os.Stdout.WriteString(checked + "\n")
		return
	}

	// A fresh process has not already cached its key in another test.
	selector := "-test.run=^" + regexp.QuoteMeta(t.Name()) + "$"
	for _, inherited := range []string{predecessor, "../escape", ""} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], selector)
		cmd.Env = append(cmd.Environ(), child+"="+inherited, env.DaemonHostKey+"="+inherited)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("with inherited key %q: %v\n%s", inherited, err, out)
		} else if !bytes.Contains(out, []byte(checked+"\n")) {
			t.Errorf("with inherited key %q: child exited without completing assertions\n%s", inherited, out)
		}
	}
}

func TestLegacyLeaseRequiresAWorkingHostname(t *testing.T) {
	setMachine(t, "this-machine", "local")
	lease := SessionLease{Host: "local", Pid: os.Getpid()}
	if !lease.local() || !lease.sameProcess() {
		t.Fatal("a legacy lease matches an actual hostname of local")
	}
	hostname = func() (string, error) { return "local", errors.New("no hostname") }
	if lease.local() || lease.sameProcess() {
		t.Fatal("a failed hostname lookup must not identify a legacy lease as local")
	}
}

// A lease names its holder's machine by key, so a renamed machine still checks
// its own holders' pids, another machine that happens to share its new name
// does not, and the name people see follows the rename.
func TestLeaseKnowsItsMachineAcrossARename(t *testing.T) {
	setTestHome(t)
	setMachine(t, "this-machine", "MacBook-Pro-2.local")
	id := "20240101-000000-aaaa"
	held, err := AcquireSessionLease(id)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	renameHost(t, "unknown0123456789ab.lan.example")
	if err := held.Renew(); err != nil {
		t.Fatal(err)
	}
	lease, ok := ReadSessionLease(id)
	if !ok || !lease.local() || lease.Host != "unknown0123456789ab.lan.example" {
		t.Fatalf("lease after the rename = %+v, want this machine's under its new name", lease)
	}

	dead := deadPid(t)
	writeLeaseFile(t, "20240101-000000-bbbb", SessionLease{Host: "MacBook-Pro-2.local", Machine: "this-machine", Pid: dead, AcquiredAt: time.Now(), HeartbeatAt: time.Now()})
	taken, err := AcquireSessionLease("20240101-000000-bbbb")
	if err != nil {
		t.Fatalf("a lease this machine's dead process held under its old name was not taken over: %v", err)
	}
	taken.Release()

	writeLeaseFile(t, "20240101-000000-cccc", SessionLease{Host: "unknown0123456789ab.lan.example", Machine: "another-machine", Pid: dead, AcquiredAt: time.Now(), HeartbeatAt: time.Now()})
	if _, err := AcquireSessionLease("20240101-000000-cccc"); !errors.Is(err, ErrSessionLeaseHeld) {
		t.Fatalf("a lease another machine with the same hostname holds was taken over on a pid check: %v", err)
	}
}

// Older builds filed the machine id under the hostname. The first load under
// the machine's key keeps that id, so the platform goes on listing the same
// machine and links into its sessions keep working.
func TestLoadMachineIdKeepsTheIdFiledUnderTheHostname(t *testing.T) {
	setTestHome(t)
	setMachine(t, "mac-0123456789ab", "MacBook-Pro-2.local")
	legacy, err := machineIdPathFor("MacBook-Pro-2.local")
	if err != nil {
		t.Fatal(err)
	}
	const filed = "0123456789abcdef0123456789abcdef"
	if err := saveMachineId(legacy, filed); err != nil {
		t.Fatal(err)
	}
	if id, err := loadMachineId(); err != nil || id != filed {
		t.Fatalf("loadMachineId() = %q, %v; want the id filed under the hostname", id, err)
	}

	renameHost(t, "dev-mbp")
	if id, err := loadMachineId(); err != nil || id != filed {
		t.Fatalf("after a rename loadMachineId() = %q, %v; want the same id", id, err)
	}
}
