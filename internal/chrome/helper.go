package chrome

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// maxSocketPath is the shortest sun_path limit, macOS's, less its terminating NUL.
const maxSocketPath = 103

// clientWriteTimeout drops a daemon that stops reading, so it can't stall the browser's messages to the others.
const clientWriteTimeout = 10 * time.Second

const acceptRetryDelay = 100 * time.Millisecond

// Listen binds the helper's socket in dir. The name carries the machine and the process: dir can be in a home folder
// that several machines share, and a socket only connects on the machine that bound it.
func Listen(ctx context.Context, dir, hostKey string) (net.Listener, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// The folder guards the socket until the chmod below, and MkdirAll keeps an existing folder's mode.
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	removeStaleSockets(dir, hostKey)
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.sock", hostKey, os.Getpid()))
	if len(path) > maxSocketPath {
		return nil, fmt.Errorf("socket path %q exceeds the unix socket path limit; set XDG_STATE_HOME to a shorter path", path)
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

// removeStaleSockets removes this machine's sockets whose helper has exited. Windows kills a helper when its browser
// disconnects, so the helper never removes its own socket there. A socket that refuses a connection isn't enough to
// remove: another helper starting now has bound its socket and not yet listened.
func removeStaleSockets(dir, hostKey string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		rest, ours := strings.CutPrefix(entry.Name(), hostKey+"-")
		number, socket := strings.CutSuffix(rest, ".sock")
		pid, err := strconv.Atoi(number)
		if !ours || !socket || err != nil {
			continue
		}
		if pid == os.Getpid() || !processAlive(pid) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

// Serve relays messages between the extension, on in and out, and the daemons that connect to ln, until the
// extension closes in or ctx ends. It closes ln, which removes its socket. version names this build to the extension.
func Serve(ctx context.Context, in io.Reader, out io.Writer, ln net.Listener, version string) error {
	r := &relay{out: out, clients: map[int64]*client{}}
	announce, err := json.Marshal(struct {
		Type    string `json:"type"`
		Version string `json:"version"`
	}{"helper", version})
	if err != nil {
		return err
	}
	r.toExtension(announce)
	ended := make(chan error, 2)
	go func() { ended <- r.accept(ln) }()
	go func() { ended <- r.readExtension(in) }()
	select {
	case err = <-ended:
	case <-ctx.Done():
		err = ctx.Err()
	}
	_ = ln.Close()
	r.close()
	return err
}

type relay struct {
	outMu sync.Mutex
	out   io.Writer

	mu      sync.Mutex
	clients map[int64]*client
	nextID  int64
	hello   []byte
	closed  bool
	serving sync.WaitGroup
}

type client struct {
	id   int64
	conn net.Conn
	// writeMu keeps each frame whole, and keeps the hello a client gets on connecting ahead of a newer one.
	writeMu sync.Mutex
}

func (c *client) send(msg []byte) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.write(msg)
}

// write closes a client that can't take msg, which ends its serve loop.
func (c *client) write(msg []byte) {
	_ = c.conn.SetWriteDeadline(time.Now().Add(clientWriteTimeout))
	if err := writeFrame(c.conn, msg); err != nil {
		_ = c.conn.Close()
	}
}

func (r *relay) toExtension(msg []byte) {
	r.outMu.Lock()
	defer r.outMu.Unlock()
	// A failed write means the browser closed the pipe, so reading in is about to end Serve.
	_ = writeFrame(r.out, msg)
}

func (r *relay) readExtension(in io.Reader) error {
	for {
		msg, err := readFrame(in, maxFromExtension)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read from the browser: %w", err)
		}
		r.fromExtension(msg)
	}
}

func (r *relay) fromExtension(msg []byte) {
	var head struct {
		Type   string `json:"type"`
		Client int64  `json:"client"`
	}
	if json.Unmarshal(msg, &head) != nil {
		return
	}
	r.mu.Lock()
	if head.Type == "hello" {
		r.hello = msg
	}
	var to []*client
	if head.Client == 0 {
		to = slices.Collect(maps.Values(r.clients))
	} else if c := r.clients[head.Client]; c != nil {
		to = []*client{c}
	}
	r.mu.Unlock()
	for _, c := range to {
		c.send(msg)
	}
}

func (r *relay) accept(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("accept daemon connections: %w", err)
		}
		// Errors such as running out of file descriptors pass, and must not end the helper.
		if err != nil {
			<-time.After(acceptRetryDelay)
			continue
		}
		r.add(conn)
	}
}

func (r *relay) add(conn net.Conn) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		_ = conn.Close()
		return
	}
	r.nextID++
	c := &client{id: r.nextID, conn: conn}
	r.clients[c.id] = c
	hello := r.hello
	// Holding the client's lock before the relay's is released puts this hello ahead of any newer one.
	c.writeMu.Lock()
	r.serving.Add(1)
	r.mu.Unlock()
	go r.serve(c, hello)
}

// serve writes hello off the accept loop, so a daemon that doesn't read can't hold up the next, then unlocks writeMu.
func (r *relay) serve(c *client, hello []byte) {
	defer r.serving.Done()
	defer r.remove(c)
	if hello != nil {
		c.write(hello)
	}
	c.writeMu.Unlock()
	for {
		msg, err := readFrame(c.conn, maxToExtension)
		if err != nil {
			return
		}
		tagged, err := withClient(msg, c.id)
		if err != nil || len(tagged) > maxToExtension {
			return
		}
		r.toExtension(tagged)
	}
}

func (r *relay) remove(c *client) {
	_ = c.conn.Close()
	r.mu.Lock()
	delete(r.clients, c.id)
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return
	}
	msg, err := json.Marshal(struct {
		Type   string `json:"type"`
		Client int64  `json:"client"`
	}{"client_closed", c.id})
	if err == nil {
		r.toExtension(msg)
	}
}

func (r *relay) close() {
	r.mu.Lock()
	r.closed = true
	for _, c := range r.clients {
		_ = c.conn.Close()
	}
	r.mu.Unlock()
	r.serving.Wait()
}

var errNotObject = errors.New("a message must be a JSON object")

// withClient sets "client" itself, so a daemon can't send as another.
func withClient(msg []byte, id int64) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(msg, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, errNotObject
	}
	fields["client"] = json.RawMessage(strconv.FormatInt(id, 10))
	// json.Marshal escapes <, > and &, which can grow a message the daemon sized to fit past maxToExtension.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(fields); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
