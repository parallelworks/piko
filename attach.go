package code

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/templates"
	"github.com/parallelworks/core/cmd/cli/internal/sshconn"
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

			resolved, err := sshconn.ResolveResourceName(ctx, sdkClient, resource)
			if err != nil {
				return err
			}
			conn, err := sshconn.ConnectSSH(ctx, sdkClient, resolved, 30)
			if err != nil {
				return err
			}
			defer conn.Close()

			dial := sshExecDialer(conn.Client, remoteProxyCommand())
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
		c := &sshExecConn{stdin: stdin, stdout: stdout, sess: sess}
		// A proxy that exits immediately (pw missing or outdated on the remote)
		// surfaces its stderr instead of a bare EOF.
		go func() {
			err := sess.Wait()
			c.mu.Lock()
			defer c.mu.Unlock()
			if err != nil && c.exitErr == nil {
				msg := strings.TrimSpace(stderr.String())
				if msg == "" {
					msg = err.Error()
				}
				c.exitErr = fmt.Errorf("remote proxy exited: %s", msg)
			}
		}()
		return c, nil
	}
}

// sshExecConn adapts an exec'd remote proxy's stdio to net.Conn. Deadlines are
// no-ops: liveness comes from the SSH transport's own keepalive, and the event
// pump reconnects on any read error.
type sshExecConn struct {
	stdin  io.WriteCloser
	stdout io.Reader
	sess   *ssh.Session

	mu      sync.Mutex
	exitErr error
}

func (c *sshExecConn) Read(p []byte) (int, error) {
	n, err := c.stdout.Read(p)
	if err != nil {
		if exit := c.takeExitErr(); exit != nil {
			return n, exit
		}
	}
	return n, err
}

func (c *sshExecConn) Write(p []byte) (int, error) {
	n, err := c.stdin.Write(p)
	if err != nil {
		if exit := c.takeExitErr(); exit != nil {
			return n, exit
		}
	}
	return n, err
}

func (c *sshExecConn) takeExitErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.exitErr
}

func (c *sshExecConn) Close() error {
	_ = c.stdin.Close()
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
