package chrome

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testHostKey = "host"

// shortDir is a folder whose sockets fit sun_path, which macOS's t.TempDir is too long for.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "chrome")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// browser plays the extension: it writes the helper's stdin and reads its stdout.
type browser struct {
	t      *testing.T
	socket string
	in     *io.PipeWriter
	out    *io.PipeReader
	served chan error
}

func startHelper(t *testing.T) *browser {
	t.Helper()
	return startHelperIn(t, shortDir(t))
}

func startHelperIn(t *testing.T, dir string) *browser {
	t.Helper()
	ln, err := Listen(t.Context(), dir, testHostKey)
	require.NoError(t, err)
	inRead, inWrite := io.Pipe()
	outRead, outWrite := io.Pipe()
	b := &browser{
		t:      t,
		socket: filepath.Join(dir, fmt.Sprintf("%s-%d.sock", testHostKey, os.Getpid())),
		in:     inWrite,
		out:    outRead,
		served: make(chan error, 1),
	}
	// t.Context ends before cleanup closes the pipe, which is what each test expects to end the helper.
	go func() { b.served <- Serve(context.WithoutCancel(t.Context()), inRead, outWrite, ln, "1.2.3") }()
	t.Cleanup(func() {
		_ = outRead.Close()
		_ = inWrite.Close()
		assert.NoError(t, <-b.served)
	})
	require.Equal(t, map[string]any{"type": "helper", "version": "1.2.3"}, b.next(), "the helper's first message announces it")
	return b
}

func (b *browser) send(msg any) {
	b.t.Helper()
	data, err := json.Marshal(msg)
	require.NoError(b.t, err)
	require.NoError(b.t, writeFrame(b.in, data))
}

func (b *browser) next() map[string]any {
	b.t.Helper()
	type frame struct {
		msg []byte
		err error
	}
	got := make(chan frame, 1)
	go func() {
		msg, err := readFrame(b.out, maxToExtension)
		got <- frame{msg, err}
	}()
	select {
	case f := <-got:
		require.NoError(b.t, f.err)
		return decode(b.t, f.msg)
	case <-time.After(10 * time.Second):
		b.t.Fatal("the extension got no message")
		return nil
	}
}

func (b *browser) connect() *daemon {
	b.t.Helper()
	conn, err := (&net.Dialer{}).DialContext(b.t.Context(), "unix", b.socket)
	require.NoError(b.t, err)
	b.t.Cleanup(func() { _ = conn.Close() })
	require.NoError(b.t, conn.SetDeadline(time.Now().Add(10*time.Second)))
	return &daemon{t: b.t, conn: conn}
}

type daemon struct {
	t    *testing.T
	conn net.Conn
}

func (d *daemon) send(msg string) {
	d.t.Helper()
	require.NoError(d.t, writeFrame(d.conn, []byte(msg)))
}

func (d *daemon) next() map[string]any {
	d.t.Helper()
	msg, err := readFrame(d.conn, maxFromExtension)
	require.NoError(d.t, err)
	return decode(d.t, msg)
}

func decode(t *testing.T, msg []byte) map[string]any {
	t.Helper()
	var fields map[string]any
	require.NoError(t, json.Unmarshal(msg, &fields))
	return fields
}

// connected connects a daemon and returns it with the client number the extension knows it by.
func (b *browser) connected() (*daemon, float64) {
	b.t.Helper()
	d := b.connect()
	d.send(`{"type":"ping"}`)
	got := b.next()
	require.Equal(b.t, "ping", got["type"])
	return d, got["client"].(float64)
}

func TestHelloReachesDaemonsThatConnectLater(t *testing.T) {
	b := startHelper(t)
	early := b.connect()
	b.send(map[string]any{"type": "hello", "browser": "Chrome"})
	assert.Equal(t, map[string]any{"type": "hello", "browser": "Chrome"}, early.next())

	late := b.connect()
	assert.Equal(t, map[string]any{"type": "hello", "browser": "Chrome"}, late.next())
}

func TestDaemonThatDoesNotReadLetsOthersConnect(t *testing.T) {
	b := startHelper(t)
	hello := map[string]any{"type": "hello", "pad": strings.Repeat("x", 8<<20)}
	b.send(hello)
	require.Equal(t, hello, b.connect().next(), "the helper keeps the hello for daemons that connect later")
	b.connect()

	next := b.connect()
	next.send(`{"type":"ping"}`)
	assert.Equal(t, hello, next.next())
	assert.Equal(t, "ping", b.next()["type"])
}

func TestHelperNumbersEachDaemonsMessages(t *testing.T) {
	b := startHelper(t)
	first := b.connect()
	first.send(`{"type":"tool_use","client":99,"tool":"BrowserTabs"}`)
	got := b.next()
	assert.Equal(t, "BrowserTabs", got["tool"])
	assert.NotEqual(t, 99.0, got["client"], "a daemon can't send as another")

	_, second := b.connected()
	assert.NotEqual(t, got["client"], second)
}

func TestHelperRelaysADaemonsTextUnescaped(t *testing.T) {
	got, err := withClient([]byte(`{"type":"tool_use","code":"a && b < c"}`), 7)
	require.NoError(t, err)
	assert.JSONEq(t, `{"client":7,"code":"a && b < c","type":"tool_use"}`, string(got))
	assert.Contains(t, string(got), `"a && b < c"`, "escaping the daemon's text grows its message")
}

func TestExtensionRepliesReachOnlyTheirDaemon(t *testing.T) {
	b := startHelper(t)
	first, firstID := b.connected()
	second, _ := b.connected()

	b.send(map[string]any{"type": "tool_result", "client": firstID})
	b.send(map[string]any{"type": "status"})

	assert.Equal(t, "tool_result", first.next()["type"])
	assert.Equal(t, "status", first.next()["type"])
	assert.Equal(t, "status", second.next()["type"], "the reply to the first daemon went to the second")
}

func TestExtensionHearsWhenADaemonDisconnects(t *testing.T) {
	b := startHelper(t)
	d, id := b.connected()
	require.NoError(t, d.conn.Close())
	assert.Equal(t, map[string]any{"type": "client_closed", "client": id}, b.next())
}

func TestDaemonSendingANonObjectIsDisconnected(t *testing.T) {
	b := startHelper(t)
	d, id := b.connected()
	d.send(`["not", "an", "object"]`)
	assert.Equal(t, map[string]any{"type": "client_closed", "client": id}, b.next())
	_, err := readFrame(d.conn, maxFromExtension)
	assert.ErrorIs(t, err, io.EOF)
}

func TestHelperEndsWhenTheBrowserClosesThePipe(t *testing.T) {
	b := startHelper(t)
	d, _ := b.connected()
	require.NoError(t, b.in.Close())

	select {
	case err := <-b.served:
		require.NoError(t, err)
		b.served <- err
	case <-time.After(10 * time.Second):
		t.Fatal("the helper kept running after the browser closed its pipe")
	}
	_, err := readFrame(d.conn, maxFromExtension)
	require.ErrorIs(t, err, io.EOF)
	assert.NoFileExists(t, b.socket)
}

func TestListenRemovesOnlyThisMachinesDeadHelpersSockets(t *testing.T) {
	dir := shortDir(t)
	exited := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	require.NoError(t, exited.Run())
	dead, alive := exited.Process.Pid, os.Getppid()
	names := map[string]bool{
		fmt.Sprintf("%s-%d.sock", testHostKey, dead):  false,
		fmt.Sprintf("%s-%d.sock", testHostKey, alive): true,
		fmt.Sprintf("other-%d.sock", dead):            true,
		testHostKey + "-notes.txt":                    true,
	}
	for name := range names {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
	}

	ln, err := Listen(t.Context(), dir, testHostKey)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	for name, kept := range names {
		if kept {
			assert.FileExists(t, filepath.Join(dir, name))
		} else {
			assert.NoFileExists(t, filepath.Join(dir, name))
		}
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, fmt.Sprintf("%s-%d.sock", testHostKey, os.Getpid())))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
}

func TestListenClosesAnExistingFolderToOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no mode bits")
	}
	dir := shortDir(t)
	require.NoError(t, os.Chmod(dir, 0o755))

	ln, err := Listen(t.Context(), dir, testHostKey)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestFramesUseNativeByteOrder(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, writeFrame(&buf, []byte(`{"type":"hello"}`)))
	assert.Equal(t, uint32(16), binary.NativeEndian.Uint32(buf.Bytes()))

	msg, err := readFrame(&buf, maxToExtension)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"hello"}`, string(msg))
}

func TestReadFrameRefusesOneOverTheLimitUnread(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, writeFrame(&buf, []byte(`{"type":"hello"}`)))
	_, err := readFrame(&buf, 15)
	require.Error(t, err)
	assert.Equal(t, 16, buf.Len(), "it read the body of a frame it refused")
}
