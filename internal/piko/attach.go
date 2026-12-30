package piko

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/templates"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
)

func newAttachCmd() *cobra.Command {
	var (
		attachModel      string
		attachEffort     string
		attachAllocation string
		attachMode       string
		attachWorkspace  string
	)
	cmd := &cobra.Command{
		Use:   "attach [flags] <resource>[/<session-id>]",
		Short: "Attach the TUI to piko sessions on a remote resource",
		Long: templates.LongDesc(`
			Connect this terminal's TUI to the piko daemon on a remote resource
			over SSH. Sessions run on the resource and use its workspace, tools and
			transcripts; this terminal shows and controls them.

			With only a resource, the session picker lists the resource's sessions.
			Append /<session-id> to attach to one directly, or pass -w with a remote
			workspace path to start a new session there.

			Needs SSH access to the resource (as for **pw ssh**) and a pw version
			with the code daemon on it; the daemon starts there automatically.
		`),
		Example: templates.Examples(`
			# Browse and resume the resource's sessions
			pw piko attach my-cluster

			# Attach to one session directly
			pw piko attach my-cluster/20260819-101500-ab12cd34

			# Start a new session in a remote workspace
			pw piko attach -w /home/user/project -m org:openai/gpt-5.2 my-cluster
		`),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resource, sessionId := splitAttachRef(args[0])
			if attachModel != "" && !strings.Contains(attachModel, "/") {
				return fmt.Errorf("invalid model format %q. Expected 'owner:provider/model-name'", attachModel)
			}
			if attachWorkspace != "" && !strings.HasPrefix(attachWorkspace, "/") {
				return errors.New("the remote workspace must be an absolute path")
			}

			sdkClient, err := host.Current().Client(cmd.Context())
			if err != nil {
				return err
			}
			// As in the local interactive mode: the TUI owns Ctrl+C, the outer
			// context only listens for termination.
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM)
			defer stop()

			sshClient, closeSSH, err := host.Current().ConnectSSH(ctx, sdkClient, resource, 30*time.Second)
			if err != nil {
				return err
			}
			defer closeSSH()

			dial := sshExecDialer(sshClient, remoteProxyCommand())
			// One probe validates the whole chain — remote pw present, daemon up,
			// protocol compatible — before the TUI takes the screen.
			if _, err := newDaemonConn(dial).status(ctx); err != nil {
				return fmt.Errorf("cannot reach the piko daemon on %s: %w (the resource needs a pw version with the code daemon)", resource, err)
			}

			spec := sessionSpec{
				workspace:    attachWorkspace,
				resumeId:     sessionId,
				resumePicker: sessionId == "" && attachWorkspace == "",
				resource:     resource,
				create: serverapi.CreateSessionRequest{
					Workspace:      attachWorkspace,
					Model:          attachModel,
					Effort:         attachEffort,
					Allocation:     attachAllocation,
					PermissionMode: attachMode,
				},
			}
			return runInteractive(ctx, dial, sdkClient, spec)
		},
	}
	cmd.Flags().StringVarP(&attachModel, "model", "m", "", "Model ID for a new session (run 'pw ai models ls' to list)")
	cmd.Flags().StringVar(&attachEffort, "effort", "", "Reasoning effort for a new session: default, none, minimal, low, medium, high, xhigh, or max")
	cmd.Flags().StringVar(&attachAllocation, "allocation", "", "Budget allocation for a new session (required for org provider models)")
	cmd.Flags().StringVar(&attachMode, "permission-mode", "", "Permission mode: read-only, accept-edits, auto, bypass-permissions, plan")
	cmd.Flags().StringVarP(&attachWorkspace, "workspace", "w", "", "Absolute workspace path on the resource for a new session")
	return cmd
}

// remoteProxyCommand is the exec the attach transport runs on the resource.
func remoteProxyCommand() string {
	return "pw code daemon proxy --ensure"
}

// splitAttachRef separates <resource>[/<session-id>]; only a suffix that looks
// like a session id splits, so resource names containing slashes still parse.
func splitAttachRef(ref string) (resource, session string) {
	if i := strings.LastIndex(ref, "/"); i >= 0 && sessionIdPattern.MatchString(ref[i+1:]) {
		return ref[:i], ref[i+1:]
	}
	return ref, ""
}

// sshExecDialer opens one daemon connection per call by executing the proxy
// bridge over its own SSH session channel.
func sshExecDialer(client *ssh.Client, command string) DaemonDialer {
	return func(ctx context.Context) (net.Conn, error) {
		sess, err := client.NewSession()
		if err != nil {
			if _, refused := errors.AsType[*ssh.OpenChannelError](err); !refused {
				err = errConnectionEnded
			}
			return nil, err
		}
		stdin, err := sess.StdinPipe()
		if err != nil {
			sess.Close()
			return nil, err
		}
		stdout, err := sess.StdoutPipe()
		if err != nil {
			sess.Close()
			return nil, err
		}
		var stderr strings.Builder
		sess.Stderr = &stderr
		if err := sess.Start(command); err != nil {
			sess.Close()
			return nil, err
		}
		c := &sshExecConn{stdin: stdin, stdout: stdout, sess: sess, exited: make(chan struct{}), closed: make(chan struct{})}
		// A proxy that exits immediately (pw missing or outdated on the remote)
		// surfaces its stderr instead of a bare EOF.
		go func() {
			defer close(c.exited)
			err := sess.Wait()
			select {
			case <-c.closed:
			default:
				c.exitErr = exitReason(err, stderr.String())
			}
		}()
		return c, nil
	}
}

var errConnectionEnded = errors.New("the connection to the remote machine ended")

// exitReason is why the remote proxy exited, from what Wait returned and what the proxy wrote to stderr. It is nil when the proxy exited without an error.
func exitReason(err error, stderr string) error {
	if err == nil {
		return nil
	}
	wrote := lastWords(stderr)
	// Most shells that can't run the proxy exit with one of these and say why last, so an error before that is from their greeting.
	if exit, ok := errors.AsType[*ssh.ExitError](err); ok && (exit.ExitStatus() == 126 || exit.ExitStatus() == 127) {
		wrote = plainEnd(ansi.Strip(stderr))
	}
	if _, ok := errors.AsType[*ssh.ExitMissingError](err); !ok {
		return fmt.Errorf("remote proxy exited: %s", cmp.Or(wrote, lastWords(err.Error())))
	}
	if wrote == "" {
		return errConnectionEnded
	}
	return fmt.Errorf("%w (the remote proxy wrote: %s)", errConnectionEnded, wrote)
}

// lastWordsWidth has the reason for an exit fit in a notice of 200 columns. After a lost connection the words can reach past that, but come after the reason.
const lastWordsWidth = 170

// errorLine starts an error, which help or a stack trace can follow. Go indents a panic that follows another, so the first of them starts the text.
var errorLine = regexp.MustCompile(`(?m)^(?:Error|panic|fatal error): `)

// lastWords is why a program exits, on one plain line: its last error and what follows, cut at the end. Without an error it is the end of text, after any notices and a shell's greeting. An error too long by itself keeps its end too, where it names its cause.
func lastWords(text string) string {
	text = ansi.Strip(text)
	if starts := errorLine.FindAllStringIndex(text, -1); len(starts) > 0 {
		text = text[starts[len(starts)-1][0]:]
		line, _, _ := strings.Cut(text, "\n")
		if ansi.StringWidth(plainLine(line)) <= lastWordsWidth {
			return ansi.Truncate(plainLine(text), lastWordsWidth, "…")
		}
		text = line
	}
	return plainEnd(text)
}

// plainEnd is the end of text on one plain line.
func plainEnd(text string) string {
	words := plainLine(text)
	return ansi.TruncateLeft(words, ansi.StringWidth(words)-lastWordsWidth, "…")
}

func plainLine(text string) string {
	return strings.Join(strings.Fields(textutil.SanitizeMetadata(text)), " ")
}

// sshExecConn adapts an exec'd remote proxy's stdio to net.Conn. Deadlines are
// no-ops: liveness comes from the SSH transport's own keepalive, and the event
// pump reconnects on any read error.
type sshExecConn struct {
	stdin  io.Writer
	stdout io.Reader
	sess   *ssh.Session

	// exited is closed once the proxy exited, with why in exitErr, unless Close came first.
	exited  chan struct{}
	exitErr error
	closed  chan struct{}
	closing sync.Once

	// ended is set once the proxy's output has ended, and idle while nothing was written since its last output.
	ended, idle atomic.Bool
}

// exitReasonWait is how long a failed read or write waits to hear why the proxy exited, which arrives right after the end of its output. A proxy that ends its output and goes on never says.
const exitReasonWait = time.Second

func (c *sshExecConn) Read(p []byte) (int, error) {
	n, err := c.stdout.Read(p)
	if n > 0 {
		c.idle.Store(true)
	}
	if err != nil {
		c.ended.Store(true)
	}
	return n, c.because(err)
}

// Write writes nothing once the proxy's output has ended, as no answer can come. When the connection was idle, HTTP then sends the request on another one. For a large request it does so only after a plain EOF.
func (c *sshExecConn) Write(p []byte) (int, error) {
	idle := c.idle.Swap(false)
	if !c.ended.Load() {
		n, err := c.stdin.Write(p)
		return n, c.because(err)
	}
	if idle {
		return 0, io.EOF
	}
	return 0, c.because(io.EOF)
}

// because is why the proxy exited in place of err, the error of a read or write, or err when there is no telling.
func (c *sshExecConn) because(err error) error {
	if err == nil {
		return nil
	}
	wait := time.NewTimer(exitReasonWait)
	defer wait.Stop()
	select {
	case <-c.exited:
	case <-c.closed:
	case <-wait.C:
	}
	select {
	case <-c.exited:
		return cmp.Or(c.exitErr, err)
	default:
		return err
	}
}

// Close ends the proxy's input with its channel. The SSH library has a data race when stdin is closed by itself during a write.
func (c *sshExecConn) Close() error {
	c.closing.Do(func() { close(c.closed) })
	return c.sess.Close()
}

type sshExecAddr struct{}

func (sshExecAddr) Network() string { return "ssh-exec" }
func (sshExecAddr) String() string  { return "pw-code-daemon-proxy" }

func (c *sshExecConn) LocalAddr() net.Addr              { return sshExecAddr{} }
func (c *sshExecConn) RemoteAddr() net.Addr             { return sshExecAddr{} }
func (c *sshExecConn) SetDeadline(time.Time) error      { return nil }
func (c *sshExecConn) SetReadDeadline(time.Time) error  { return nil }
func (c *sshExecConn) SetWriteDeadline(time.Time) error { return nil }
