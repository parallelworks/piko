package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/parallelworks/piko/templates"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/hostkey"
	"github.com/parallelworks/piko/internal/process"
	"github.com/parallelworks/piko/internal/stagedimage"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/spf13/cobra"
)

func newDaemonCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Manage the piko app-server daemon",
		Long: templates.LongDesc(`
			The daemon hosts live piko sessions on a local Unix socket, so a
			session outlives the terminal that started it and can be reattached
			from this machine, from **pw piko attach** on another machine, or from
			the web app when remote control is on.

			**pw piko** starts the daemon automatically and it keeps running until
			stopped. When pw is updated, the daemon starts one from the new version
			and hands its sessions over, each as soon as it is between turns; on
			Windows it is replaced once idle instead. Its socket and log
			(**code-daemon-<machine>.log**) live under **~/.local/state/pw**.
		`),
		Example: templates.Examples(`
			# Check whether the daemon is running and how many sessions it hosts
			pw piko daemon status

			# Stop it, for example at the end of a CI job that ran pw piko -p
			pw piko daemon stop
		`),
	}
	cmd.AddCommand(newDaemonRunCmd(), newDaemonStartCmd(), newDaemonStopCmd(), newDaemonStatusCmd(), newDaemonProxyCmd(), newDaemonEnsureCmd(), newDaemonBusyCmd(), newDaemonBackendsCmd(), newDaemonRunCommandCmd())
	return cmd
}

// newDaemonBackendsCmd is how a daemon this binary would replace learns which backends it was built with.
func newDaemonBackendsCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "backends",
		Short:       "Print the backends this build of piko has, as JSON",
		Hidden:      true,
		Args:        cobra.NoArgs,
		Annotations: map[string]string{"skipUpdateCheck": "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(backends.Names())
		},
	}
}

// newDaemonProxyCmd bridges stdio to this machine's daemon socket. It is the
// remote half of `pw piko attach`: deployed agents' SSH servers accept only
// session and direct-tcpip channels, so attach execs this over a session
// channel instead of forwarding the unix socket directly. Running here also
// resolves the socket path with the remote host's own hostname and state dir,
// so the local side needs no discovery.
func newDaemonProxyCmd() *cobra.Command {
	var ensure, trustedBridge bool
	cmd := &cobra.Command{
		Use:    "proxy",
		Short:  "Bridge stdio to the daemon socket (the pw piko attach transport)",
		Hidden: true,
		// Machine-to-machine transport: an update check would be a round trip per bridge.
		Annotations: map[string]string{"skipUpdateCheck": "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if ensure {
				if err := ensureDaemon(ctx); err != nil {
					return err
				}
			}
			if trustedBridge {
				return runTrustedBridge(ctx, cmd.InOrStdin(), cmd.OutOrStdout())
			}
			conn, err := dialDaemon(ctx)
			if err != nil {
				return fmt.Errorf("dial daemon socket: %w (is the daemon running? try --ensure)", err)
			}
			defer conn.Close()
			return proxyStdio(conn, os.Stdin, os.Stdout)
		},
	}
	cmd.Flags().BoolVar(&ensure, "ensure", false, "Start the daemon first if it is not running")
	cmd.Flags().BoolVar(&trustedBridge, "trusted-bridge", false, "Bridge with a status line; the authenticated caller must overwrite X-PW-User on every HTTP and WebSocket request")
	return cmd
}

// newDaemonBusyCmd is for whatever decides whether this machine may be stopped, such as the workspace's API.
func newDaemonBusyCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "busy",
		Short:       "Print whether the daemon is still working, as JSON, without starting it",
		Hidden:      true,
		Annotations: map[string]string{"skipUpdateCheck": "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			status, err := DaemonStatus(cmd.Context())
			// A daemon on another protocol still answers what it is doing.
			if err != nil && status == nil && !daemonUnreachable(err) {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(serverapi.DaemonBusy{Busy: status != nil && status.Busy})
		},
	}
}

// newDaemonEnsureCmd is for a bridge on this machine that relays to the daemon's socket itself, such as the
// workspace's API: pw starts the daemon and judges its protocol, and the bridge dials the socket it names.
func newDaemonEnsureCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "ensure",
		Short:       "Start the daemon if it is not running, and print the socket it listens on as JSON",
		Hidden:      true,
		Annotations: map[string]string{"skipUpdateCheck": "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			socket, err := ensureDaemonSocket(cmd.Context())
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(socket)
		},
	}
}

func ensureDaemonSocket(ctx context.Context) (serverapi.DaemonSocket, error) {
	if err := ensureDaemon(ctx); err != nil {
		return serverapi.DaemonSocket{}, err
	}
	conn, err := dialDaemon(ctx)
	if err != nil {
		return serverapi.DaemonSocket{}, err
	}
	defer conn.Close()
	if err := checkRemoteProxyProtocol(ctx, conn); err != nil {
		return serverapi.DaemonSocket{}, err
	}
	return serverapi.DaemonSocket{Socket: conn.RemoteAddr().String(), ProtocolVersion: serverapi.ProtocolVersion}, nil
}

// Remote proxy status codes, relayed verbatim by the agent. Stable wire.
const (
	remoteProxyOK               = "OK"
	remoteProxyErrNoDaemon      = "no_daemon"
	remoteProxyErrDaemonOutdate = "daemon_outdated"
)

// One status line before bridging, so the far end learns why a bridge failed.
func runTrustedBridge(ctx context.Context, in io.Reader, out io.Writer) error {
	dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	conn, err := dialDaemon(dialCtx)
	cancel()
	if err != nil {
		return writeRemoteProxyErr(out, remoteProxyErrNoDaemon, fmt.Sprintf("no piko daemon is reachable on this machine (%v); run `%s` on it to start one", err, host.Current().PikoCommand()))
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := checkRemoteProxyProtocol(ctx, conn); err != nil {
		return writeRemoteProxyErr(out, remoteProxyErrDaemonOutdate, fmt.Sprintf("cannot verify the daemon protocol (%v); run `%s daemon stop` then `%s` to restart it", err, host.Current().PikoCommand(), host.Current().PikoCommand()))
	}
	if _, err := io.WriteString(out, remoteProxyOK+"\n"); err != nil {
		return err
	}
	return proxyStdio(conn, in, out)
}

// Probe the connection we will bridge so a daemon restart cannot invalidate the protocol check.
func checkRemoteProxyProtocol(ctx context.Context, conn net.Conn) error {
	status, err := serverapi.ProbeStatus(ctx, conn)
	if err != nil {
		return err
	}
	return checkDaemonProtocol(status.ProtocolVersion)
}

func writeRemoteProxyErr(out io.Writer, code, msg string) error {
	msg = strings.NewReplacer("\r", " ", "\n", " ").Replace(msg)
	if _, err := fmt.Fprintf(out, "ERR %s %s\n", code, msg); err != nil {
		return err
	}
	return fmt.Errorf("%s: %s", code, msg)
}

// proxyStdio bridges a stream pair onto a socket connection, half-close aware:
// the input ending means the client finished writing, not that it is done
// reading the response still in flight.
func proxyStdio(conn net.Conn, in io.Reader, out io.Writer) error {
	go func() {
		_, _ = io.Copy(conn, in)
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
	}()
	_, err := io.Copy(out, conn)
	return err
}

// cleanupSweepInterval paces the daemon's session-store housekeeping; the
// sweep is cheap relative to the listing traffic and only reclaims files at
// least an hour old, so a tight pace buys nothing.
const cleanupSweepInterval = 6 * time.Hour

func newDaemonRunCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "run",
		Short:  "Run the daemon in the foreground",
		Hidden: true,
		// The daemon checks for updates itself, for as long as it runs.
		Annotations: map[string]string{"skipUpdateCheck": "true"},
		RunE: func(cmd *cobra.Command, args []string) error {
			// Taken before anything here can start a subprocess, which would
			// inherit the key a daemon handing over passed this one.
			hostkey.Current()
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			platformClient := daemonPlatformClient(ctx)
			client, err := platformClient()
			if err != nil {
				return err
			}
			// The daemon produces the garbage this sweep reclaims — a lease
			// heartbeat publishes a write temp every 20s per hosted session — and
			// on a machine driven only through the daemon nothing else ever runs
			// retention, orphan-lease reclaim, or the temp sweep. Periodic, not
			// once: the daemon is the long-lived process, so a start-time sweep
			// would never reclaim anything produced after minute zero.
			go func() {
				for {
					func() {
						defer recoverDaemonGoroutine("store housekeeping")
						CleanupOldSessions(settings.LoadCode().SessionRetentionDays, "")
						sweepStateDirTemps()
						sweepAntigravityLogins(ctx)
						stagedimage.Reclaim()
					}()
					select {
					case <-ctx.Done():
						return
					case <-time.After(cleanupSweepInterval):
					}
				}
			}()
			server := newAppServer(ctx, client, runningPw().release)
			server.newClient = platformClient
			return server.serve(ctx)
		},
	}
}

// daemonPlatformClient refreshes the host's client, whose selection never changes inside the daemon, so a sign-in in another shell reaches it.
func daemonPlatformClient(ctx context.Context) func() (*parallelworks.Client, error) {
	return func() (*parallelworks.Client, error) {
		host.Current().Refresh()
		return codePlatformClient(ctx)
	}
}

// daemonLogPath carries the machine for the same reason the socket does: the
// state dir can be a shared cluster home, and one shared name would let a
// second node's start rotate the file out from under the first daemon's
// inherited fd.
func daemonLogPath() (string, error) {
	return appdirs.StateFile("code-daemon-" + hostkey.Current() + ".log")
}

// maxDaemonLogBytes caps the daemon log, which carries every session's hook and
// MCP subprocess output. The state dir lives in the user's home, which on a
// cluster is quota'd and shared with the session store itself.
const maxDaemonLogBytes = 8 << 20

// rotateDaemonLog keeps one previous log rather than growing without bound.
// The bound is per start, not per lifetime: the daemon writes through the fd it
// was forked with, so it cannot reopen the file underneath itself, and a daemon
// left up for weeks still grows. Capping that needs the daemon to log through
// an indirection rather than inherited stdio.
func rotateDaemonLog(path string) {
	info, err := os.Stat(path)
	if err != nil || info.Size() < maxDaemonLogBytes {
		return
	}
	_ = os.Rename(path, path+".1")
}

// openDaemonLog opens the log a daemon about to start writes to, rotated first.
func openDaemonLog() (*os.File, string, error) {
	logPath, err := daemonLogPath()
	if err != nil {
		return nil, "", err
	}
	// Append rather than truncate: a start that follows a crash must not wipe the
	// log explaining why the last daemon died.
	rotateDaemonLog(logPath)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, "", err
	}
	return logFile, logPath, nil
}

func newDaemonStartCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Start the daemon in the background",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			status, err := DaemonStatus(ctx)
			if err == nil {
				fmt.Printf("Daemon already running (pid %d)\n", status.Pid)
				return nil
			}
			// A daemon that answered but disagreed on the protocol is still live;
			// starting a second one would put two writers on the same store.
			if status != nil || !daemonUnreachable(err) {
				return err
			}
			status, err = StartDaemon(ctx)
			if err != nil {
				return err
			}
			fmt.Printf("Daemon started (pid %d)\n", status.Pid)
			return nil
		},
	}
}

func newDaemonStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the daemon",
		Long: templates.LongDesc(`
			Stop the daemon. Running turns and background commands end and every
			hosted session closes; the sessions stay saved and can be resumed with
			**pw piko --resume**.
		`),
		RunE: func(cmd *cobra.Command, args []string) error {
			stopped, err := stopDaemon(cmd.Context())
			if err != nil {
				return err
			}
			if !stopped {
				fmt.Println("Daemon is not running")
				return nil
			}
			fmt.Println("Daemon stopped")
			return nil
		},
	}
}

// stopDaemon is shutdownDaemon for good: with no daemon to follow, it stops the background commands left running too.
func stopDaemon(ctx context.Context) (bool, error) {
	stopped, err := shutdownDaemon(ctx)
	if _, stopping := errors.AsType[daemonStoppingError](err); err == nil || stopping {
		stopEverySavedCommand()
	}
	return stopped, err
}

// daemonStoppingError is a daemon that accepted the shutdown but was not seen to finish it.
type daemonStoppingError struct{ error }

func (e daemonStoppingError) Unwrap() error { return e.error }

// shutdownDaemon asks the running daemon to exit and waits until the socket
// and its teardown lock are free; false means nothing was listening.
func shutdownDaemon(ctx context.Context) (bool, error) {
	client, err := DaemonClient()
	if err != nil {
		return false, err
	}
	// Bounded like the status probe: a daemon wedged after accepting the
	// connection would otherwise hang the caller with nothing to give up on.
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://daemon/v1/shutdown", nil)
	if err != nil {
		return false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		if daemonUnreachable(err) {
			return false, nil
		}
		return false, err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return false, fmt.Errorf("daemon refused shutdown: %s", resp.Status)
	}
	// Shutdown is asynchronous, so returning here would let a follow-up start
	// race the daemon that still owns the socket.
	if err := awaitDaemonExit(ctx); err != nil {
		return false, daemonStoppingError{err}
	}
	return true, nil
}

// ensureDaemon guarantees a serviceable, protocol-compatible daemon serves
// this machine's socket: absent, it is started; protocol-stale and idle, it is
// restarted (nothing is lost — transcripts live on disk); protocol-stale with
// live sessions, the caller is refused, since killing another client's running
// turns is not this invocation's call to make. A daemon reporting itself
// unhealthy is replaced per its Health verdict.
func ensureDaemon(ctx context.Context) error {
	status, err := DaemonStatus(ctx)
	if err == nil {
		if status.Health == serverapi.HealthLoginSessionEnded {
			return moveOffEndedLoginSession(ctx, status)
		}
		replace, notice := daemonReplacementNeeded(status)
		if !replace {
			return nil
		}
		fmt.Fprintln(os.Stderr, notice)
		if _, err := shutdownDaemon(ctx); err != nil {
			return err
		}
		_, err = StartDaemon(ctx)
		return err
	}
	switch {
	case status != nil:
		if status.Sessions > 0 {
			return fmt.Errorf("%w (it hosts %d live session(s); finish them or run `%s daemon stop`)", err, status.Sessions, host.Current().PikoCommand())
		}
		if _, err := shutdownDaemon(ctx); err != nil {
			return err
		}
	case !daemonUnreachable(err):
		return err
	}
	_, err = StartDaemon(ctx)
	return err
}

// daemonReplacementNeeded decides whether a protocol-compatible daemon must be
// replaced anyway. A deleted executable is replaced unconditionally: macOS
// refuses Security.framework calls from such a process, so TLS — and every
// turn, live sessions included — is already dead and nothing is being
// preserved. A merely replaced executable (pw was updated) still works, so it
// waits for the daemon to go idle.
func daemonReplacementNeeded(status *serverapi.Status) (bool, string) {
	switch status.Health {
	case serverapi.HealthExecutableDeleted:
		return true, fmt.Sprintf("Replacing the piko daemon (pid %d): its executable was deleted (a `go run` binary, or pw was removed), which breaks all TLS on macOS.", status.Pid)
	case serverapi.HealthExecutableReplaced:
		if status.Sessions == 0 {
			return true, fmt.Sprintf("Restarting the piko daemon (pid %d): pw was updated since it started.", status.Pid)
		}
	case serverapi.HealthLoginSessionEnded:
		return false, fmt.Sprintf("The piko daemon (pid %d) lost the macOS login session it started in, so it can't look up users, resolve host names or verify certificates. Run `%s` in a new terminal to move its sessions to a new daemon.", status.Pid, host.Current().PikoCommand())
	}
	return false, ""
}

func moveOffEndedLoginSession(ctx context.Context, status *serverapi.Status) error {
	command := host.Current().PikoCommand()
	if loginSessionEnded() {
		fmt.Fprintf(os.Stderr, "The piko daemon (pid %d) and this shell have both lost their macOS login session, so neither can look up users, resolve host names or verify certificates. Run `%s` in a new terminal to move the daemon's sessions to a new daemon.\n", status.Pid, command)
		return nil
	}
	err := takeOverDaemon(ctx)
	if err == nil {
		fmt.Fprintf(os.Stderr, "Started a new piko daemon: the one before it (pid %d) lost the macOS login session it started in. Each of its sessions moves over once its turn ends.\n", status.Pid)
		return nil
	}
	if now, statusErr := DaemonStatus(ctx); statusErr == nil && now.Pid != status.Pid {
		fmt.Fprintf(os.Stderr, "The piko daemon (pid %d) lost the macOS login session it started in; a new daemon (pid %d) serves this computer now, and each of the old one's sessions moves to it once its turn ends.\n", status.Pid, now.Pid)
		return nil
	}
	if !status.Busy {
		fmt.Fprintf(os.Stderr, "Restarting the piko daemon (pid %d): the macOS login session it started in ended, so it could no longer look up users, resolve host names or verify certificates.\n", status.Pid)
		if _, err := shutdownDaemon(ctx); err != nil {
			return err
		}
		_, err := StartDaemon(ctx)
		return err
	}
	fmt.Fprintf(os.Stderr, "The piko daemon (pid %d) lost the macOS login session it started in, and its sessions could not move to a new daemon: %v. To replace it now, stopping what it runs, use `%s daemon stop`, then `%s`.\n", status.Pid, err, command, command)
	return nil
}

func newDaemonStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show daemon status",
		Long: templates.LongDesc(`
			Show the daemon's pid, version, live session count, and whether remote
			session start is allowed, with its permission ceiling.
		`),
		RunE: func(cmd *cobra.Command, args []string) error {
			status, err := DaemonStatus(cmd.Context())
			if err != nil {
				// Only an unreachable socket means "not running"; a protocol
				// mismatch or a misconfigured state dir is a real failure to report.
				if status != nil || !daemonUnreachable(err) {
					return err
				}
				fmt.Println("Daemon is not running")
				return nil
			}
			fmt.Printf("Daemon running: pid %d, version %s, protocol v%d, %d live session(s)\n",
				status.Pid, status.Version, status.ProtocolVersion, status.Sessions)
			if _, notice := daemonReplacementNeeded(status); notice != "" {
				fmt.Println(notice)
			} else if status.Health != "" {
				fmt.Printf("Health: %s (replaced automatically once idle)\n", status.Health)
			}
			if status.RemoteStart {
				fmt.Printf("Remote session start: on; remote permission ceiling %s\n", status.RemoteMaxPermissionMode)
			} else {
				fmt.Printf("Remote session start: off (run /rc setup in piko to turn it on); remote permission ceiling %s\n", status.RemoteMaxPermissionMode)
			}
			return nil
		},
	}
}

// DaemonStatus asks the daemon for its status over the Unix socket.
func DaemonStatus(ctx context.Context) (*serverapi.Status, error) {
	client, err := DaemonClient()
	if err != nil {
		return nil, err
	}
	// Each call builds its own transport; the start/stop poll loops run dozens of
	// them, so a pooled idle connection per probe would outlive the command.
	defer client.CloseIdleConnections()
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://daemon/v1/status", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return readDaemonStatus(resp)
}

func readDaemonStatus(resp *http.Response) (*serverapi.Status, error) {
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("daemon status: %s", resp.Status)
	}
	var status serverapi.Status
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		return nil, err
	}
	return &status, checkDaemonProtocol(status.ProtocolVersion)
}

// socketAccepting reports whether anything is bound to the daemon socket,
// protocol agreement aside: an incompatible daemon still owns the socket and
// the store. A successful connect proves something is listening, which is the
// question actually being asked; an HTTP round-trip could only add false
// negatives (a live daemon merely slow, swapped out, or blocked on a stalled
// network home), and unlinking its socket over one puts two daemons on one
// store.
func socketAccepting(ctx context.Context, path string) bool {
	return dialSocket(ctx, path) == nil
}

// dialSocket connects to the daemon socket and hangs up.
func dialSocket(ctx context.Context, path string) error {
	dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialCtx, "unix", path)
	if err != nil {
		return err
	}
	_ = conn.Close()
	return nil
}

// daemonExitWait bounds how long `stop` waits for the daemon to finish. It
// covers full teardown — SessionEnd hooks, MCP subprocess reaping, lease
// releases — not just the socket going away.
var daemonExitWait = 60 * time.Second

// awaitDaemonExit blocks until the daemon is fully stopped: nothing answers on
// the socket and the daemon's life-long socket lock has been released, which
// happens only after every session is torn down. Waiting on the socket alone
// would report success while SessionEnd hooks and lease releases are still
// running, letting a scripted `stop && start` overlap the two daemons.
func awaitDaemonExit(ctx context.Context) error {
	deadline := time.After(daemonExitWait)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if daemonFullyStopped(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return errors.New("daemon accepted the shutdown but has not finished tearing its sessions down")
		case <-ticker.C:
		}
	}
}

// daemonFullyStopped reports that nothing answers on the sockets this
// machine's daemon may serve and no live process holds their locks.
func daemonFullyStopped(ctx context.Context) bool {
	sockets, err := daemonSockets()
	if err != nil {
		return false
	}
	for i, path := range sockets {
		if socketAccepting(ctx, path) {
			return false
		}
		// Probing creates the lock file, which an older build's socket may never have had.
		if i > 0 {
			if _, err := os.Stat(path + ".lock"); errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		held, err := appdirs.ProbeFileLock(path)
		// With the state dir gone there is no lock left for a successor to contend for.
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || held {
			return false
		}
	}
	return true
}

// wsaEMFILE is how Windows reports EMFILE for a socket.
const wsaEMFILE = syscall.Errno(10024)

// daemonUnreachable distinguishes "nothing is listening" from a daemon that
// answered with a problem or a local misconfiguration.
func daemonUnreachable(err error) bool {
	var opErr *net.OpError
	if !errors.As(err, &opErr) {
		return false
	}
	// A dial that timed out is a daemon too wedged or slow to answer, not an
	// absent one; forking a second daemon at its socket helps nobody.
	if opErr.Timeout() {
		return false
	}
	// A process out of file descriptors can't find out whether one is there.
	if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, wsaEMFILE) {
		return false
	}
	// A socket this user may not open is not an absent daemon; reporting it as
	// one sends `daemon start` at a path it cannot bind either.
	return !errors.Is(err, fs.ErrPermission)
}

// daemonGone reports a connect that found no daemon, never a request it may have taken before failing.
func daemonGone(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial" && daemonUnreachable(err)
}

// daemonRunArgs runs the daemon with this process's selection, or it would silently resolve credentials against the
// default context.
func daemonRunArgs() []string {
	return append(host.Current().Args("daemon", "run"), host.Current().SelectionArgs()...)
}

func daemonBackendsArgs() []string { return host.Current().Args("daemon", "backends") }

// StartDaemon forks the daemon into its own session (gpg-agent style) and
// waits until it answers on the socket, returning the status that answered.
func StartDaemon(ctx context.Context) (*serverapi.Status, error) {
	exe, err := host.Current().Executable()
	if err != nil {
		return nil, err
	}
	// A `go run` temp binary is deleted the moment go run exits, and the daemon
	// outlives it. On macOS a process whose executable is gone fails every
	// Security.framework call — all TLS dies with SecPolicyCreateSSL errors —
	// so warn while the path is still recognizable.
	if strings.Contains(exe, string(filepath.Separator)+"go-build") {
		fmt.Fprintf(os.Stderr, "Warning: starting the piko daemon from a `go run` temp binary (%s); it is deleted when go run exits and the daemon's TLS will start failing. Use a built binary: go build -o pw ./cmd/cli\n", exe)
	}
	logFile, logPath, err := openDaemonLog()
	if err != nil {
		return nil, err
	}
	defer logFile.Close()

	cmd := exec.CommandContext(context.WithoutCancel(ctx), exe, daemonRunArgs()...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = process.DaemonEnv(ctx)
	cmd.SysProcAttr = process.DaemonSysProcAttr()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// Reap rather than Release: an unreaped child that dies on startup lingers as
	// a zombie that still answers signal 0, so nothing short of the full deadline
	// would notice a daemon that failed immediately (an expired login, say).
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	socketPath, socketPathErr := DaemonSocketPath()
	start := time.Now()
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		if status, err := DaemonStatus(ctx); err == nil {
			return status, nil
		}
		select {
		case waitErr := <-exited:
			// A rival `daemon start` that won the socket lock makes this child
			// refuse to bind and exit. It only refuses because the winner already
			// answers, so ask once more before calling the start a failure.
			if status, err := DaemonStatus(ctx); err == nil {
				return status, nil
			}
			if waitErr != nil {
				return nil, fmt.Errorf("daemon exited during startup (%w); check %s", waitErr, logPath)
			}
			return nil, fmt.Errorf("daemon exited during startup; check %s", logPath)
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
		if time.Since(start) < 15*time.Second {
			continue
		}
		// A predecessor still tearing its sessions down holds the socket lock
		// for up to daemonExitWait past `stop`, and the child waits it out
		// before binding; failing at 15s would report a doomed start for a
		// launch that is about to succeed. Extend while a live process holds
		// the lock, up to that teardown budget.
		if time.Since(start) < daemonExitWait+15*time.Second && socketPathErr == nil {
			if held, err := appdirs.ProbeFileLock(socketPath); err == nil && held {
				continue
			}
		}
		return nil, fmt.Errorf("daemon did not become ready; check %s", logPath)
	}
}
