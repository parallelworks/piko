//go:build !windows

package code

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// A daemon an older build started serves the socket named after the hostname
// until it stops, so clients still reach it rather than starting a second
// daemon beside it, and `daemon stop` waits for it.
func TestClientsReachTheDaemonAnOlderBuildStarted(t *testing.T) {
	setTestHome(t)
	setShortStateDir(t)
	setMachine(t, "mac-0123456789ab", "MacBook-Pro-2.local")
	legacy, err := daemonSocketPathFor("MacBook-Pro-2.local")
	if err != nil {
		t.Skipf("socket path unusable in this environment: %v", err)
	}
	serveUnix(t, legacy, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(serverapi.Status{ProtocolVersion: serverapi.ProtocolVersion, Pid: 4242})
	}))

	status, err := DaemonStatus(t.Context())
	if err != nil || status.Pid != 4242 {
		t.Fatalf("DaemonStatus() = %+v, %v; want the older build's daemon", status, err)
	}
	if daemonFullyStopped(t.Context()) {
		t.Fatal("the older build's daemon read as stopped while it answers")
	}
}
