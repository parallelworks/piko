package code

import (
	"os"
	"strings"
	"sync"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
)

// The state dir can be a cluster home shared across nodes, so the files only
// one daemon per machine may use (socket, lock, log, machine id) and each
// session lease carry a name for the machine. The hostname tells nodes apart
// but does not hold still: a Mac with no HostName set takes its name from
// whatever network it is on, and a daemon that read one name when it started
// would treat its successor, reading another, as a different machine.

// hostname is os.Hostname; tests replace it to rename the machine.
var hostname = os.Hostname

// hardwareKey names the machine by its hardware where the platform has a
// stable id for it; tests turn it off to exercise the hostname fallback.
var hardwareKey = hardwareHostKey

// hostKey is the name this process gives its machine, resolved once: a daemon
// taking over keeps its predecessor's, so the two agree on their files and
// leases whatever the hostname does in between.
var hostKey = sync.OnceValue(resolveHostKey)

func resolveHostKey() string {
	if key, ok := env.TakeDaemonHostKey(); ok && validHostKey(key) {
		return key
	}
	if key, ok := hardwareKey(); ok {
		return key
	}
	return currentHostname()
}

// validHostKey keeps an inherited key to one plain path segment.
func validHostKey(key string) bool {
	return key != "" && key != "." && key != ".." && !strings.ContainsAny(key, `/\`)
}

// currentHostname is the machine's hostname now, which is what older builds
// named its state files and leases by, and what people see it as.
func currentHostname() string {
	host, err := hostname()
	if err != nil || host == "" {
		return "local"
	}
	return host
}
