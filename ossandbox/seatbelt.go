package ossandbox

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// seatbeltBase is what every sandboxed command may do whatever the policy. The default leaves other processes' information open, so it has its own denial; a pseudo-terminal's device opens only with the extension the kernel grants the process that allocated it.
const seatbeltBase = `(version 1)
(deny default)
(allow process-exec)
(allow process-fork)
(allow signal (target same-sandbox))
(deny process-info*)
(allow process-info-listpids)
(allow process-info* (target same-sandbox))
(allow sysctl-read)
(allow file-read*)
(deny file-read-data (regex #"^/dev/."))
(allow file-read-data (literal "/dev/null") (literal "/dev/zero") (literal "/dev/random") (literal "/dev/urandom") (literal "/dev/tty") (literal "/dev/fd") (regex #"^/dev/fd/[0-9]+$"))
(allow file-write-data (literal "/dev/null") (literal "/dev/tty") (regex #"^/dev/fd/[0-9]+$"))
(allow file-ioctl (literal "/dev/tty") (regex #"^/dev/ttys[0-9]+$"))
(allow mach-lookup (global-name "com.apple.system.opendirectoryd.libinfo"))
(allow ipc-posix-sem)
(allow pseudo-tty)
(allow file-read-data file-write-data file-ioctl (literal "/dev/ptmx"))
(allow file-read-data file-write-data (require-all (regex #"^/dev/ttys[0-9]+$") (extension "com.apple.sandbox.pty")))
`

// seatbeltLocalhost opens loopback only. Seatbelt's localhost also lets a command listen on the host's other addresses, and no rule refuses who connects there.
const seatbeltLocalhost = `(allow network-bind (local ip "localhost:*"))
(allow network-inbound (local ip "localhost:*"))
(allow network-outbound (remote ip "localhost:*"))
`

// seatbeltNetwork opens IP networking, with the system resolver and certificate trust evaluation.
const seatbeltNetwork = `(allow network-bind (local ip "*:*"))
(allow network-inbound (local ip "*:*"))
(allow network-outbound (remote ip "*:*"))
(allow network-outbound (remote unix-socket (literal "/private/var/run/mDNSResponder")))
(allow mach-lookup (global-name "com.apple.trustd.agent"))
`

// seatbeltArgs are sandbox-exec's arguments for p, ahead of the command. Paths ride in -D parameters, never in the profile's text, so no path can change a rule.
func seatbeltArgs(p Policy) []string {
	var b strings.Builder
	var args []string
	param := func(path string) string {
		key := "P" + strconv.Itoa(len(args)/2)
		args = append(args, "-D", key+"="+path)
		return key
	}
	// Seatbelt takes the last rule that matches, so each carve-out follows the rule it carves.
	rule := func(action, operation string, paths []string) {
		if len(paths) == 0 {
			return
		}
		fmt.Fprintf(&b, "(%s %s", action, operation)
		for _, path := range paths {
			fmt.Fprintf(&b, " (subpath (param %q))", param(path))
		}
		b.WriteString(")\n")
	}

	b.WriteString(seatbeltBase)
	if p.StateDir != "" {
		// Metadata stays open, so git and getcwd still walk through it.
		rule("deny", "file-read-data", []string{p.StateDir})
		inState, _ := split(p.Unlocked, p.StateDir)
		rule("allow", "file-read-data", slices.Concat(p.StateReadable, inState))
	}
	rule("allow", "file-write*", p.Writable)
	locked := p.Locked
	if p.StateDir != "" {
		locked = append([]string{p.StateDir}, locked...)
	}
	rule("deny", "file-write*", locked)
	rule("allow", "file-write*", p.Unlocked)
	rule("deny", "file-write*", p.Protected)
	rule("allow", "file-write*", p.Unprotected)
	// Past every allowance, a carve-out such as .agents/worktrees included.
	if p.OtherStateDir != "" {
		rule("deny", "file-read-data file-write*", []string{p.OtherStateDir})
		locked = append([]string{p.OtherStateDir}, locked...)
	}
	rule("deny", "file-write*", p.Git)
	rule("deny", "file-write*", p.Programs)
	for _, dir := range p.NoGit {
		// Any case: macOS's disks usually ignore it, and git then takes .GIT for .git.
		fmt.Fprintf(&b, "(deny file-write* (require-all (subpath (param %q)) (regex #\"/\\.[gG][iI][tT](/|$)\")))\n", param(dir))
	}
	for _, link := range p.Links {
		fmt.Fprintf(&b, "(deny file-write* (literal (param %q)))\n", param(link))
	}

	switch {
	case p.Network:
		b.WriteString(seatbeltNetwork)
	case p.Localhost:
		b.WriteString(seatbeltLocalhost)
	}
	for _, socket := range p.Sockets {
		fmt.Fprintf(&b, "(allow network-outbound (remote unix-socket (literal (param %q))))\n", param(socket))
	}
	// After every allowance: no grant reopens either daemon.
	for _, state := range []string{p.StateDir, p.OtherStateDir} {
		if state != "" {
			fmt.Fprintf(&b, "(deny network-outbound (remote unix-socket (subpath (param %q))))\n", param(state))
		}
	}
	// After every allowance: an XPC service runs outside its caller's sandbox.
	b.WriteString("(deny mach-lookup (xpc-service-name-regex #\"\"))\n")
	// 110 is F_TRANSFEREXTENTS, which takes a read-only file's preallocated space without a write the file rules see; 80, undocumented, also reaches the kernel on a read-only descriptor.
	b.WriteString("(deny system-fcntl (fcntl-command 80) (fcntl-command 110))\n")
	// Seatbelt matches paths, so moving a folder above a protected path would carry that path to a name no rule covers.
	for _, dir := range ancestors(slices.Concat(locked, p.Protected, p.Git, p.Programs, p.Links)...) {
		fmt.Fprintf(&b, "(deny file-write-unlink (literal (param %q)))\n", param(dir))
	}
	return append(args, "-p", b.String())
}
