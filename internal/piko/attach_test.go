package piko

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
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

// remoteProgram stands in for the program attach runs on a resource, on the resource's end of its channel. The channel closes when it returns. With a nil one the resource opens no channel, as when a user has too many.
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
			if program == nil {
				_ = opened.Reject(ssh.Prohibited, "open failed")
				continue
			}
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

// The race detector finds an input that is closed during the write.
func TestClosingAConnectionDuringAWriteEndsTheProgram(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ended := make(chan struct{})
		dial, _ := dialRemoteProgram(t, func(channel ssh.Channel) {
			_, _ = io.Copy(io.Discard, channel)
			close(ended)
		})
		conn, err := dial(t.Context())
		require.NoError(t, err)
		written := fail(conn.Write)
		_ = conn.Close()
		<-written
		<-ended
	})
}

func TestLostConnectionIsNotToldAsAnExit(t *testing.T) {
	for wrote, want := range map[string]string{
		"":                            "the connection to the remote machine ended",
		"Started a new piko daemon\n": "the connection to the remote machine ended (the remote proxy wrote: Started a new piko daemon)",
	} {
		synctest.Test(t, func(t *testing.T) {
			dial, here := dialRemoteProgram(t, func(channel ssh.Channel) {
				_, _ = io.WriteString(channel.Stderr(), wrote)
				_, _ = io.Copy(io.Discard, channel)
			})
			conn, err := dial(t.Context())
			require.NoError(t, err)
			read := fail(conn.Read)
			synctest.Wait()
			here.Close()
			require.EqualError(t, (<-read).err, want)
		})
	}
}

func TestRequestWithoutAChannelSaysWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		program remoteProgram
		lost    bool
		want    string
	}{
		"the SSH connection ended":      {goesOn, true, `Get "http://daemon/v1/status": the connection to the remote machine ended`},
		"the resource opens no channel": {nil, false, `Get "http://daemon/v1/status": ssh: rejected: administratively prohibited ("open failed")`},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dial, here := dialRemoteProgram(t, tc.program)
				if tc.lost {
					here.Close()
					synctest.Wait()
				}
				_, err := newDaemonConn(dial).status(t.Context())
				require.EqualError(t, err, tc.want)
			})
		})
	}
}

// answer takes up to limit requests on channel and answers them, counting them in taken.
func answer(channel ssh.Channel, limit int, taken *atomic.Int32) {
	requests := bufio.NewReader(channel)
	for range limit {
		request, err := http.ReadRequest(requests)
		if err != nil {
			return
		}
		if _, err := io.Copy(io.Discard, request.Body); err != nil {
			return
		}
		taken.Add(1)
		_, _ = io.WriteString(channel, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}")
	}
}

// HTTP keeps an idle connection while the read on it waits for the reason, and sends a request that isn't written to it on another one.
func TestRequestAfterAnIdleConnectionEndedIsSentOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		end  remoteProgram
		size int
	}{
		"small, the program goes on": {goesOn, 1},
		"large, the program goes on": {goesOn, 64 << 10},
		"small, the program fails":   {exits("broken pipe\n", 1), 1},
		"large, the program fails":   {exits("broken pipe\n", 1), 64 << 10},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var opened, taken atomic.Int32
				dial, _ := dialRemoteProgram(t, func(channel ssh.Channel) {
					if opened.Add(1) > 1 {
						answer(channel, math.MaxInt, &taken)
						return
					}
					answer(channel, 1, &taken)
					tc.end(channel)
				})
				conn := newDaemonConn(dial)
				require.NoError(t, conn.call(t.Context(), http.MethodGet, "/v1/status", nil, nil))
				synctest.Wait()
				start := time.Now()
				require.NoError(t, conn.call(t.Context(), http.MethodPost, "/v1/sessions", make([]byte, tc.size), nil))
				require.Zero(t, time.Since(start), "the request waited for the reason")
				require.EqualValues(t, 2, taken.Load(), "requests taken")
			})
		})
	}
}

// HTTP tries each idle connection and then a single new one, so the request fails soon and reaches the daemon at most once.
func TestRequestGivesUpWhenEveryNewConnectionEnds(t *testing.T) {
	for _, idle := range []int32{0, 2} {
		for _, arrives := range []int32{0, 1} {
			for _, size := range []int{1, 64 << 10} {
				t.Run(fmt.Sprintf("%d idle, %d arrives, %d bytes", idle, arrives, size), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						// Ends the calls if a connection never gets its request, or if the last call goes on opening connections.
						ctx, cancel := context.WithTimeout(t.Context(), time.Second)
						defer cancel()
						var opened, waiting, arrived atomic.Int32
						ready := make(chan struct{})
						dial, _ := dialRemoteProgram(t, func(channel ssh.Channel) {
							requests := bufio.NewReader(channel)
							take := func() {
								if _, err := http.ReadRequest(requests); err == nil {
									arrived.Add(1)
								}
							}
							n := opened.Add(1)
							if n > idle {
								if arrives > 0 {
									take()
								}
								exits("no space left on device\n", 1)(channel)
								return
							}
							if _, err := http.ReadRequest(requests); err == nil && waiting.Add(1) == idle {
								close(ready)
							}
							// Each waits until all have a request, as HTTP gives an idle one the request of another that is still being opened.
							select {
							case <-ready:
							case <-ctx.Done():
								return
							}
							_, _ = io.WriteString(channel, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}")
							_ = channel.CloseWrite()
							take()
						})
						conn := newDaemonConn(dial)
						var asked sync.WaitGroup
						for range idle {
							asked.Go(func() {
								if err := conn.call(ctx, http.MethodGet, "/v1/status", nil, nil); err != nil {
									t.Error(err)
								}
							})
						}
						asked.Wait()
						synctest.Wait()
						err := conn.call(ctx, http.MethodPost, "/v1/sessions", make([]byte, size), nil)
						require.ErrorContains(t, err, "remote proxy exited: no space left on device")
						require.Equal(t, idle+1, opened.Load(), "connections opened")
						require.Equal(t, arrives, arrived.Load(), "requests that arrived")
					})
				})
			}
		}
	}
}

// A request that is partly written isn't sent again, so it says why it failed.
func TestRequestUnderWaySaysWhyTheRemoteProxyExited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var taken atomic.Int32
		dial, _ := dialRemoteProgram(t, func(channel ssh.Channel) {
			answer(channel, 1, &taken)
			_, _ = http.ReadRequest(bufio.NewReader(channel))
			time.Sleep(time.Millisecond) //nolint:forbidigo // until the request fills the channel's window and waits
			_, _ = io.WriteString(channel.Stderr(), "no space left on device\n")
			_ = channel.CloseWrite()
			time.Sleep(time.Millisecond) //nolint:forbidigo // until the end of the output arrives
			// The request goes on from here.
			_, _ = io.CopyN(io.Discard, channel, 1<<20)
			exits("", 1)(channel)
		})
		conn := newDaemonConn(dial)
		require.NoError(t, conn.call(t.Context(), http.MethodGet, "/v1/status", nil, nil))
		synctest.Wait()
		err := conn.call(t.Context(), http.MethodPost, "/v1/sessions/s1/images", make([]byte, 3<<20), nil)
		require.ErrorContains(t, err, "remote proxy exited: no space left on device")
	})
}

func TestRemoteProxysWordsAreShownPlainAndShort(t *testing.T) {
	const (
		notFound = " bash: pw: command not found"
		notReady = "Error: daemon did not become ready; check /home/user/.local/state/pw/code-daemon-node1.log"
		refused  = ": connect: connection refused"
		help     = "\nUsage:\n  pw code daemon proxy [flags]\n\nFlags:\n      --ensure   Start the daemon first if it is not running\n  -h, --help     help for proxy\n"
		trace    = "\n\ngoroutine 1 [running]:\nmain.ensureDaemon({0x103b2c1d0, 0x14000110000})\n\t/src/daemon_command.go:412 +0x2c\nmain.main()\n\t/src/main.go:31 +0x54\nruntime.main()\n"
	)
	long := strings.Repeat("x", 66<<10)
	for wrote, want := range map[string]string{
		"\x1b[2J\x1b]0;title\x07Welcome\r\n\r\nbash: \x1b[31mpw\x1b[0m: command\u202e not found\n": "Welcome bash: pw: command not found",
		long + "\n" + notFound + "\n":                                           "…" + strings.Repeat("x", lastWordsWidth-len(notFound)) + notFound,
		long + "\n\x1b[31m" + notReady + "\n":                                   notReady,
		"Welcome\n" + notReady + help:                                           notReady + " Usage: pw code daemon proxy [flags] Flags: --ensure Start the daemon first if …",
		"Error: no module named pw\n" + notReady:                                notReady,
		"Error: " + long + refused + help:                                       "…" + strings.Repeat("x", lastWordsWidth-len(refused)) + refused,
		"panic: assignment to entry in nil map" + trace:                         "panic: assignment to entry in nil map goroutine 1 [running]: main.ensureDaemon({0x103b2c1d0, 0x14000110000}) /src/daemon_command.go:412 +0x2c main.main() /src/main.go:31…",
		"panic: the first [recovered]\n\tpanic: the second" + trace:             "panic: the first [recovered] panic: the second goroutine 1 [running]: main.ensureDaemon({0x103b2c1d0, 0x14000110000}) /src/daemon_command.go:412 +0x2c main.main() /src/m…",
		"runtime: goroutine stack exceeds\nfatal error: stack overflow" + trace: "fatal error: stack overflow goroutine 1 [running]: main.ensureDaemon({0x103b2c1d0, 0x14000110000}) /src/daemon_command.go:412 +0x2c main.main() /src/main.go:31 +0x54 run…",
	} {
		require.EqualError(t, exitReason(errors.New("Process exited with status 1"), wrote), "remote proxy exited: "+want)
	}
}

// The shell says last why it can't run the proxy, after any error in its greeting. A proxy that ran says its own error.
func TestShellThatCannotRunTheProxySaysWhyAfterItsGreeting(t *testing.T) {
	const (
		notFound   = " bash: pw: command not found"
		notAllowed = " bash: /usr/local/bin/pw: Permission denied"
		notReady   = "Error: daemon did not become ready"
	)
	long := strings.Repeat("x", 2*lastWordsWidth)
	end := func(reason string) string {
		return "…" + strings.Repeat("x", lastWordsWidth-len(reason)) + reason
	}
	for name, greeting := range map[string]string{"text after an error": "Error: no module named pw\n" + long, "a long error": "panic: " + long} {
		for _, tc := range []struct {
			status      uint32
			wrote, want string
		}{
			{127, notFound, end(notFound)},
			{126, notAllowed, end(notAllowed)},
			{1, notReady, notReady},
		} {
			t.Run(fmt.Sprintf("%s, status %d", name, tc.status), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					dial, _ := dialRemoteProgram(t, exits(greeting+"\x1b[0m\n"+tc.wrote+"\n", tc.status))
					conn, err := dial(t.Context())
					require.NoError(t, err)
					require.EqualError(t, (<-fail(conn.Read)).err, "remote proxy exited: "+tc.want)
				})
			})
		}
	}
}
