package code

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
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

func TestResolveHostKey(t *testing.T) {
	noHardware := func() (string, bool) { return "", false }
	tests := []struct {
		name      string
		inherited string
		hardware  func() (string, bool)
		hostname  func() (string, error)
		want      string
	}{
		{name: "a successor keeps its predecessor's key", inherited: "mac-0123456789ab", hardware: func() (string, bool) { return "mac-ba9876543210", true }, want: "mac-0123456789ab"},
		{name: "an inherited key that is not a plain name is ignored", inherited: "../escape", hardware: noHardware, want: "MacBook-Pro-2.local"},
		{name: "the hardware names the machine over the hostname", hardware: func() (string, bool) { return "mac-0123456789ab", true }, want: "mac-0123456789ab"},
		{name: "without a hardware id the hostname does", hardware: noHardware, want: "MacBook-Pro-2.local"},
		{name: "a machine with no hostname is local", hardware: noHardware, hostname: func() (string, error) { return "", errors.New("no hostname") }, want: "local"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prevHardware, prevHostname := hardwareKey, hostname
			t.Cleanup(func() { hardwareKey, hostname = prevHardware, prevHostname })
			hardwareKey = tt.hardware
			hostname = func() (string, error) { return "MacBook-Pro-2.local", nil }
			if tt.hostname != nil {
				hostname = tt.hostname
			}
			if tt.inherited != "" {
				t.Setenv(env.DaemonHostKey, tt.inherited)
			}
			if got := resolveHostKey(); got != tt.want {
				t.Fatalf("resolveHostKey() = %q, want %q", got, tt.want)
			}
			if _, set := os.LookupEnv(env.DaemonHostKey); set {
				t.Fatal("the inherited key stayed in the environment for the daemon's subprocesses")
			}
		})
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
