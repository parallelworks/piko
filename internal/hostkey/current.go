package hostkey

import (
	"os"
	"sync"

	"github.com/parallelworks/piko/internal/env"
)

// Hostname is os.Hostname; tests replace it to rename the machine.
var Hostname = os.Hostname

// Current is this machine's key, resolved once so the daemon keeps using the
// same files and leases across a hostname change. A successor inherits its predecessor's key.
// Tests replace it.
var Current = sync.OnceValue(func() string {
	inherited, _ := env.TakeDaemonHostKey()
	return resolve(inherited, hardwareHostKey, Hostname)
})
