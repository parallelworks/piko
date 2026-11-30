// Package ossandbox selects an OS sandbox and runs a shell command under its supported restrictions.
package ossandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Method is how a sandboxed command is confined.
type Method string

const (
	MethodSeatbelt Method = "seatbelt"
	MethodBwrap    Method = "bwrap"
	MethodLandlock Method = "landlock"
	MethodSeccomp  Method = "seccomp"
)

// ErrUnavailable denotes known host unavailability, never an unexpected probe or launch error.
var ErrUnavailable = errors.New("OS sandbox unavailable")

var ErrUnsupported = fmt.Errorf("%w: pw code has no OS sandbox on this platform", ErrUnavailable)

// Wrap selects a backend for callers that have not selected one during authorization.
func Wrap(ctx context.Context, p Policy, shell, command, dir string) (Command, error) {
	method, err := Available(ctx)
	if err != nil {
		return Command{}, err
	}
	return WrapMethod(ctx, method, p, shell, command, dir)
}

// Policy is what a sandboxed command may do. Paths are absolute and resolved through symlinks, as the kernel sees them.
type Policy struct {
	// Writable are the folders a command may write in.
	Writable []string
	// Locked are never writable, wherever they lie, such as the user's settings; Unlocked are carved back out of them.
	Locked, Unlocked []string
	// Protected stay read-only inside Writable, such as .agents; Unprotected are carved back out of them. bubblewrap protects only those that exist, or it would make the rest on the host to mount over them, but for the folders in Dirs.
	Protected, Unprotected []string
	// Git are repositories' git directories and the .git of their worktrees and submodules: read-only past every carve-out, as a commit, a hook or a submodule written there would run a program in the user's own git.
	Git []string
	// Programs are folders PATH searches inside Writable: read-only past every carve-out, as a program a command put there would run outside the sandbox the next time pw, a hook or an approved command looks one up.
	Programs []string
	// NoGit are folders in which no path named .git, or under one, is written, whether it exists yet or not. Only Seatbelt can match a name; bubblewrap protects the repositories in Git.
	NoGit []string
	// Links are symlinks as spelled on the way to a protected path, which a command could otherwise replace to send pw somewhere else. Seatbelt keeps each as it is; bubblewrap can't, so it refuses a policy with one it could write.
	Links []string
	// Dirs are the Locked, Protected and Git folders bubblewrap makes, empty, where one is missing in a writable folder, so it can mount over it.
	Dirs []string
	// StateDir is pw's state directory: no command writes it, reaches the daemon's sockets in it, or reads it but StateReadable and the Unlocked in it, as the session tokens pw keeps there would reach its own servers.
	StateDir      string
	StateReadable []string
	// Sockets are the only Unix sockets a command may connect to under Seatbelt. bubblewrap can't tell sockets apart, so it refuses making any, and a policy listing one.
	Sockets []string
	// Network allows IP networking; Localhost allows only loopback, which bubblewrap gives every command a private one of.
	Network, Localhost bool
	// Env are variables the command runs with, such as build caches moved under Writable.
	Env map[string]string
}

// Command is a sandboxed command line and the files it starts with.
type Command struct {
	Argv []string
	// Files are the command's file descriptors from 3 on, in order, as exec.Cmd's ExtraFiles takes them. The caller closes them once the command started.
	Files   []*os.File
	Method  Method
	prepare func(*Command, *exec.Cmd) error
}

// Prepare sets the launcher's env, directory and descriptors after the caller sets those for the target. Call before Start; defer Close on the original Command.
func (c *Command) Prepare(cmd *exec.Cmd) error {
	if c.prepare == nil {
		return nil
	}
	return c.prepare(c, cmd)
}

// Close closes the files the command was to start with.
func (c *Command) Close() {
	for _, f := range c.Files {
		_ = f.Close()
	}
}

// Environ is what a command sandboxed by m runs with besides its own environment.
func (p Policy) Environ(m Method) map[string]string {
	env := maps.Clone(p.Env)
	if env == nil {
		env = map[string]string{}
	}
	env["PW_SANDBOX"] = string(m)
	if !p.Network {
		env["PW_SANDBOX_NETWORK_DISABLED"] = "1"
	}
	return env
}

// ancestors are the folders above each path, without the filesystem root.
func ancestors(paths ...string) []string {
	var out []string
	for _, p := range paths {
		for dir := filepath.Dir(p); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			if !slices.Contains(out, dir) {
				out = append(out, dir)
			}
		}
	}
	return out
}

// within reports path being dir or under it.
func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}

// AllowsApproval excludes bubblewrap: it cannot protect missing workspace config or new .git directories by name.
func (p Policy) AllowsApproval(method Method) bool {
	return method.Full() && !p.Network && !p.Localhost && len(p.Sockets) == 0
}
