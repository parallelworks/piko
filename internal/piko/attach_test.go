package piko

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/host/hosttest"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func TestAttachConnectsToTheResourceWithoutItsSession(t *testing.T) {
	platform := &hosttest.Platform{URL: "https://platform.test"}
	platform.Resolve("pwt_attach")
	resources := &hosttest.Resources{}
	h := hosttest.DevelopmentBuild
	h.Platform, h.Resources = platform, resources
	hosttest.Set(t, h)

	cmd := newAttachCmd()
	cmd.SetArgs([]string{"my-cluster/20260819-101500-ab12cd34"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	require.EqualError(t, cmd.ExecuteContext(t.Context()), "the test has no resource my-cluster to connect to")
	require.Equal(t, []string{"my-cluster"}, resources.SSHAsked())
}

// bufferedConn is an end of a net.Pipe that doesn't wait for the other end to read, as both ends of an SSH handshake write first.
type bufferedConn struct {
	net.Conn
	out  chan []byte
	done chan struct{}
	once sync.Once
	// mute drops what is written from then on, as a network that has stalled does.
	mute atomic.Bool
}

func newBufferedConn(conn net.Conn) *bufferedConn {
	c := &bufferedConn{Conn: conn, out: make(chan []byte, 256), done: make(chan struct{})}
	go func() {
		for {
			select {
			case p := <-c.out:
				if _, err := conn.Write(p); err != nil {
					return
				}
			case <-c.done:
				return
			}
		}
	}()
	return c
}

func (c *bufferedConn) Write(p []byte) (int, error) {
	if c.mute.Load() {
		return len(p), nil
	}
	select {
	case c.out <- bytes.Clone(p):
		return len(p), nil
	case <-c.done:
		return 0, net.ErrClosed
	}
}

func (c *bufferedConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

// remoteProgram stands in for the program attach runs on a resource, on the resource's end of its channel. The channel closes when it returns.
type remoteProgram func(channel ssh.Channel)

// exits writes message to the program's error output, ends its output and exits with status a moment later. The end of the output and the exit reach piko one after the other.
func exits(message string, status uint32) remoteProgram {
	return func(channel ssh.Channel) {
		_, _ = io.WriteString(channel.Stderr(), message)
		_ = channel.CloseWrite()
		time.Sleep(10 * time.Millisecond) //nolint:forbidigo // the gap between the two is what the tests are about
		_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
	}
}

// dialRemoteProgram connects over SSH to a resource that runs program for each connection piko opens. here is piko's end of the SSH connection.
func dialRemoteProgram(t *testing.T, program remoteProgram) (dial DaemonDialer, here *bufferedConn) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	hostKey, err := ssh.NewSignerFromKey(key)
	require.NoError(t, err)
	near, far := net.Pipe()
	here = newBufferedConn(near)
	resource := newBufferedConn(far)
	var running sync.WaitGroup
	running.Go(func() {
		config := &ssh.ServerConfig{NoClientAuth: true}
		config.AddHostKey(hostKey)
		_, channels, requests, err := ssh.NewServerConn(resource, config)
		if err != nil {
			t.Errorf("the resource's end of the SSH connection: %v", err)
			return
		}
		go ssh.DiscardRequests(requests)
		for opened := range channels {
			channel, requests, err := opened.Accept()
			if err != nil {
				return
			}
			running.Go(func() {
				for request := range requests {
					_ = request.Reply(true, nil)
					if request.Type == "exec" {
						running.Go(func() {
							defer channel.Close()
							program(channel)
						})
					}
				}
			})
		}
	})
	conn, channels, requests, err := ssh.NewClientConn(here, "resource", &ssh.ClientConfig{HostKeyCallback: ssh.FixedHostKey(hostKey.PublicKey())})
	require.NoError(t, err)
	client := ssh.NewClient(conn, channels, requests)
	t.Cleanup(func() {
		client.Close()
		resource.Close()
		running.Wait()
	})
	return sshExecDialer(client, remoteProxyCommand()), here
}

func TestAttachSaysWhyTheRemoteProxyExited(t *testing.T) {
	for name, tc := range map[string]struct {
		program remoteProgram
		want    string
	}{
		"with a message":    {exits("bash: pw: command not found\n", 127), "remote proxy exited: bash: pw: command not found"},
		"without a message": {exits("", 1), "remote proxy exited: Process exited with status 1"},
		"without an error":  {exits("", 0), "EOF"},
		"in the reply's way": {func(channel ssh.Channel) {
			_, _ = http.ReadRequest(bufio.NewReader(channel))
			_, _ = io.WriteString(channel, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{")
			exits("dial daemon socket: connection refused\n", 1)(channel)
		}, "remote proxy exited: dial daemon socket: connection refused"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dial, _ := dialRemoteProgram(t, tc.program)
				_, err := newDaemonConn(dial).status(t.Context())
				require.ErrorContains(t, err, tc.want)
			})
		})
	}
}

// failed is a read or write that has ended: its error, and how long it took.
type failed struct {
	err  error
	took time.Duration
}

// fail runs a read or write that is to fail, and answers once it has. The end of the output wakes only one of several reads, so a test has one at a time, as HTTP and a websocket do.
func fail(op func([]byte) (int, error)) <-chan failed {
	ended := make(chan failed, 1)
	go func() {
		start := time.Now()
		_, err := op(make([]byte, 1))
		ended <- failed{err, time.Since(start)}
	}()
	return ended
}

// brokenPipe is an input that is gone.
type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func (brokenPipe) Close() error              { return nil }

func TestEveryCallerHearsWhyTheRemoteProxyExited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dial, _ := dialRemoteProgram(t, exits("no space left on device\n", 1))
		conn, err := dial(t.Context())
		require.NoError(t, err)
		conn.(*sshExecConn).stdin = brokenPipe{}
		for _, ended := range []<-chan failed{fail(conn.Read), fail(conn.Write), fail(conn.Write)} {
			require.EqualError(t, (<-ended).err, "remote proxy exited: no space left on device")
			// As HTTP does once a read or write fails, which mustn't keep the reason from the others.
			conn.Close()
		}
		require.EqualError(t, (<-fail(conn.Read)).err, "remote proxy exited: no space left on device")
	})
}

// goesOn ends the program's output and keeps it running until its input ends.
func goesOn(channel ssh.Channel) {
	_ = channel.CloseWrite()
	_, _ = io.Copy(io.Discard, channel)
}

func TestRemoteProxyThatDoesNotExitHoldsNoOneUpForLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dial, _ := dialRemoteProgram(t, goesOn)
		conn, err := dial(t.Context())
		require.NoError(t, err)
		defer conn.Close()
		read := <-fail(conn.Read)
		require.Equal(t, io.EOF, read.err)
		require.Equal(t, exitReasonWait, read.took)
	})
}

func TestConnectionPikoClosesFailsAtOnceAndWithoutAReason(t *testing.T) {
	for name, tc := range map[string]struct {
		program remoteProgram
		stalled bool
	}{
		"while the program runs":              {program: func(channel ssh.Channel) { _, _ = io.Copy(io.Discard, channel) }},
		"while a read waits for the reason":   {program: goesOn},
		"while the machine no longer answers": {program: goesOn, stalled: true},
		"before the program fails": {program: func(channel ssh.Channel) {
			_, _ = io.Copy(io.Discard, channel)
			exits("broken pipe\n", 1)(channel)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dial, here := dialRemoteProgram(t, tc.program)
				conn, err := dial(t.Context())
				require.NoError(t, err)
				read := fail(conn.Read)
				synctest.Wait()
				here.mute.Store(tc.stalled)
				// It answers EOF when the program ends first.
				_ = conn.Close()
				for _, end := range []failed{<-read, <-fail(conn.Read), <-fail(conn.Write)} {
					require.Equal(t, failed{err: io.EOF}, end)
				}
			})
		})
	}
}

func TestLostConnectionIsNotToldAsAnExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dial, here := dialRemoteProgram(t, func(channel ssh.Channel) { _, _ = io.Copy(io.Discard, channel) })
		conn, err := dial(t.Context())
		require.NoError(t, err)
		read := fail(conn.Read)
		synctest.Wait()
		here.Close()
		require.EqualError(t, (<-read).err, "the connection to the remote machine was lost")
	})
}
