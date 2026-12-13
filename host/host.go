// Package host is what piko needs from the program that runs it, which calls Set before running any of piko.
package host

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	parallelworks "github.com/parallelworks/sdk/go/v8"
)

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
	// CredentialsFile holds this program's sign-in, which piko's sandbox keeps commands away from.
	CredentialsFile() (string, error)
	// ProgramName is the program running piko, as messages tell the user to type it.
	ProgramName() string
	// PikoCommand is how the user types piko here.
	PikoCommand() string
	// NamesPiko reports a word naming a program that runs piko.
	NamesPiko(word string) bool
}

// Update is a build of the program running piko newer than the one asked about.
type Update struct {
	Version string
	// Canary marks a Version that names a build, as canary builds share their release.
	Canary bool
	// Host is where the update comes from.
	Host string
}

// ErrNotNewer is an Updater finding no newer build to install.
var ErrNotNewer = errors.New("there is no newer build to install")

// Pending is an update found and ready to install.
type Pending interface {
	Update() Update
	// Install puts it at path once it is verified, reporting each new whole percent of the download to progress.
	Install(ctx context.Context, path string, progress func(percent int)) error
}

// Updater installs newer builds of the program running piko over the binary its daemon runs from.
type Updater interface {
	// Check reports a build newer than this one, or nil where there is none or it can't tell.
	Check(ctx context.Context, client *parallelworks.Client) *Update
	// InstallNewer puts a build newer than this one at path, failing with ErrNotNewer where there is none.
	InstallNewer(ctx context.Context, client *parallelworks.Client, path string) error
	// Prepare finds a build newer than onDisk, failing with ErrNotNewer where there is none.
	Prepare(ctx context.Context, client *parallelworks.Client, onDisk Version) (Pending, error)
	// MayAutoUpdate reports that nothing else updates this binary, so piko's settings decide whether it does.
	MayAutoUpdate(ctx context.Context) bool
	// Retry says how soon to try an install that failed with err again, and up to how many times in a row.
	Retry(err error) (after time.Duration, times int)
	// AdminHint tells the user how an administrator installs u.
	AdminHint(u Update) string
}

type Host interface {
	Build
	Install
	Updater
	Platform
	Resources
	Selection
	Login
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
