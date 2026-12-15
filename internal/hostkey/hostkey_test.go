package hostkey

import (
	"errors"
	"testing"
)

func TestResolve(t *testing.T) {
	const inheritedKey = "predecessor.local"
	const hardwareKey = "mac-0123456789ab"
	const hostname = "MacBook-Pro-2.local"

	for _, tt := range []struct {
		name         string
		inherited    string
		hardware     string
		host         string
		hostErr      error
		want         string
		wantHardware bool
		wantHostname bool
	}{
		{name: "inherited beats hardware and hostname", inherited: inheritedKey, hardware: hardwareKey, host: hostname, want: inheritedKey},
		{name: "hardware beats hostname", hardware: hardwareKey, host: hostname, want: hardwareKey, wantHardware: true},
		{name: "hostname without hardware", host: hostname, want: hostname, wantHardware: true, wantHostname: true},
		{name: "empty hostname", want: "local", wantHardware: true, wantHostname: true},
		{name: "hostname lookup error", host: hostname, hostErr: errors.New("no hostname"), want: "local", wantHardware: true, wantHostname: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var lookedUpHardware, lookedUpHostname bool
			got := resolve(tt.inherited, func() (string, bool) {
				lookedUpHardware = true
				return tt.hardware, tt.hardware != ""
			}, func() (string, error) {
				lookedUpHostname = true
				return tt.host, tt.hostErr
			})
			if got != tt.want || lookedUpHardware != tt.wantHardware || lookedUpHostname != tt.wantHostname {
				t.Errorf("resolve = %q (hardware lookup: %t, hostname lookup: %t), want %q (%t, %t)", got, lookedUpHardware, lookedUpHostname, tt.want, tt.wantHardware, tt.wantHostname)
			}
		})
	}
}

func TestResolveIgnoresInvalidInheritedKeys(t *testing.T) {
	for _, inherited := range []string{".", "..", "../escape", "/absolute", `parent\child`} {
		const fallback = "current-host"
		got := resolve(inherited, func() (string, bool) { return "", false }, func() (string, error) { return fallback, nil })
		if got != fallback {
			t.Errorf("resolve with inherited %q = %q, want %q", inherited, got, fallback)
		}
	}
}
