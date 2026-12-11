// Package testrace keeps processes a race-built test binary starts of itself from sleeping at exit.
package testrace

import (
	"os"
	"strings"
)

// GORACE is this process's GORACE with the race runtime's one-second sleep at exit turned off.
func GORACE() string {
	return strings.TrimSpace(os.Getenv("GORACE") + " atexit_sleep_ms=0") //nolint:gocritic // only tests import this, and GORACE is the race runtime's setting, not piko's
}

// NoExitSleep turns that sleep off for every process this one starts, for a TestMain whose binary runs copies of itself.
func NoExitSleep() {
	_ = os.Setenv("GORACE", GORACE())
}
