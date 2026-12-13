// Package host is what piko needs from the program that runs it, which calls Set before running any of piko.
package host

import "sync/atomic"

// Version is a build of the program running piko: canary builds share a release, so only their builds tell them apart.
type Version struct{ Release, Build string }

type Build interface {
	Version() Version
	// Development reports a build that was never released, which never updates itself.
	Development() bool
	// UserAgent names piko on its model requests.
	UserAgent() string
}

type Install interface {
	// Executable is the file this program runs from, to start again, watch for replacement, or copy.
	Executable() (string, error)
	// Args are the arguments after Executable that run piko's subcommand sub.
	Args(sub ...string) []string
	// ReopenArgs are the arguments after this process's own argv[0] that, in Environ, run piko's subcommand sub as
	// this process was run, so a window reopened on them names piko as this one does.
	ReopenArgs(sub ...string) []string
	// Environ is the environment for this process to start itself again as it runs.
	Environ() []string
	// Link adds the command that runs piko beside the program at path, returning what it added or "" for nothing.
	Link(path string) (string, error)
	// ProgramName is the program running piko, as messages tell the user to type it.
	ProgramName() string
	// PikoCommand is how the user types piko here.
	PikoCommand() string
	// NamesPiko reports a word naming a program that runs piko.
	NamesPiko(word string) bool
}

type Host interface {
	Build
	Install
}

var current atomic.Pointer[Host]

// Set makes h the host piko runs under.
func Set(h Host) { current.Store(&h) }

// Current is the host Set gave, and panics before Set: piko can't tell its own version or binary without one.
func Current() Host {
	if h := current.Load(); h != nil && *h != nil {
		return *h
	}
	panic("piko has no host: the program running it must call host.Set before running any of piko") //nolint:forbidigo // a caller invariant; any default would run the wrong binary or claim the wrong version.
}
