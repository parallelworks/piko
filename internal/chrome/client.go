package chrome

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrNotConnected = errors.New("the browser extension isn't connected: no Chrome with the Parallel Works extension runs on this computer")
	ErrTooLarge     = errors.New("the input is too large for the browser connection; send less in each call")
	ErrClosed       = errors.New("the browser connection closed during the call; the action may already have run, so check the page before you repeat it")
)

const (
	// clientFieldRoom is what the helper adds to each message, ,"client":N, at its longest.
	clientFieldRoom = len(`,"client":-9223372036854775808`)
	// The helper sends the browser's hello as a daemon connects, once the extension has said it.
	helloTimeout = 5 * time.Second
	writeTimeout = 10 * time.Second
)

// Client connects a daemon to the browser extension through the helper on this computer. It connects at the first
// call, and again at the first call after the connection closes.
type Client struct {
	dirs    []string
	hostKey string
	onStop  func(session string)
	nextID  atomic.Uint64

	// dialMu is held while connecting, so parallel calls share one connection.
	dialMu sync.Mutex
	mu     sync.Mutex
	conn   *conn
}

// NewClient looks for helpers' sockets in dirs. onStop runs when the user stops a session's turn from the browser.
func NewClient(dirs []string, hostKey string, onStop func(session string)) *Client {
	return &Client{dirs: dirs, hostKey: hostKey, onStop: onStop}
}

// Call runs a tool call for session s. The extension gets s's description first, when this connection hasn't had it.
func (c *Client) Call(ctx context.Context, s Session, call ToolCall) (Result, error) {
	cn, err := c.connect(ctx)
	if err != nil {
		return Result{}, err
	}
	if err := cn.describe(s, true); err != nil {
		return Result{}, err
	}
	id := strconv.FormatUint(c.nextID.Add(1), 10)
	msg, err := marshal(toolUseMessage{Type: "tool_use", ID: id, Session: s.ID, Tool: call.Tool, Input: call.Input, TabID: call.TabID, Site: call.Site, Frames: call.Frames})
	if err != nil {
		return Result{}, err
	}
	// The helper disconnects a daemon whose message the browser would refuse, which would fail every other call too.
	if len(msg)+clientFieldRoom > maxToExtension {
		return Result{}, ErrTooLarge
	}
	answer := cn.expect(id)
	defer cn.forget(id)
	if err := cn.sendFiles(id, call.Files); err != nil {
		return Result{}, err
	}
	if err := cn.write(msg); err != nil {
		return Result{}, err
	}
	select {
	case m := <-answer:
		return m.answer()
	case <-cn.closed:
		// The reader hands over an answer before it closes, and select picks at random when both are ready.
		select {
		case m := <-answer:
			return m.answer()
		default:
			return Result{}, ErrClosed
		}
	case <-ctx.Done():
		if msg, err := marshal(cancelMessage{Type: "cancel", ID: id}); err == nil {
			_ = cn.write(msg)
		}
		return Result{}, context.Cause(ctx)
	}
}

// Update sends s's new description, if the extension has an older one on this connection. A session the extension
// doesn't know gets its description at its next call.
func (c *Client) Update(s Session) error {
	if cn := c.live(); cn != nil {
		return cn.describe(s, false)
	}
	return nil
}

// End tells the extension that a session it knows ended.
func (c *Client) End(session string, reason EndReason) error {
	cn := c.live()
	if cn == nil || !cn.forgetSession(session) {
		return nil
	}
	msg, err := marshal(sessionEndMessage{Type: "session_end", Session: session, Reason: reason})
	if err != nil {
		return err
	}
	return cn.write(msg)
}

// Browser names the browser the extension runs in, or "" while there is no connection.
func (c *Client) Browser() string {
	if cn := c.live(); cn != nil {
		return cn.hello.Browser
	}
	return ""
}

func (c *Client) live() *conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil || c.conn.isClosed() {
		return nil
	}
	return c.conn
}

func (c *Client) connect(ctx context.Context) (*conn, error) {
	c.dialMu.Lock()
	defer c.dialMu.Unlock()
	if cn := c.live(); cn != nil {
		return cn, nil
	}
	nc, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	cn := &conn{nc: nc, pending: map[string]chan incoming{}, described: map[string][]byte{}, ready: make(chan struct{}), closed: make(chan struct{})}
	go cn.read(c.onStop)
	timer := time.NewTimer(helloTimeout)
	defer timer.Stop()
	select {
	case <-cn.ready:
	case <-cn.closed:
		return nil, ErrNotConnected
	case <-timer.C:
		_ = nc.Close()
		return nil, ErrNotConnected
	case <-ctx.Done():
		_ = nc.Close()
		return nil, context.Cause(ctx)
	}
	switch {
	case cn.hello.Protocol < ProtocolVersion:
		_ = nc.Close()
		return nil, fmt.Errorf("the Parallel Works extension speaks version %d of piko's browser protocol, and this piko needs %d: update the extension", cn.hello.Protocol, ProtocolVersion)
	case cn.hello.Protocol > ProtocolVersion:
		_ = nc.Close()
		return nil, fmt.Errorf("the Parallel Works extension speaks version %d of piko's browser protocol, and this piko speaks %d: update piko", cn.hello.Protocol, ProtocolVersion)
	}
	c.mu.Lock()
	c.conn = cn
	c.mu.Unlock()
	return cn, nil
}

// dial connects to the newest of this computer's helpers that answers. Each browser profile runs its own helper.
func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	type socket struct {
		path     string
		modified time.Time
	}
	var sockets []socket
	for _, dir := range c.dirs {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasPrefix(name, c.hostKey+"-") || !strings.HasSuffix(name, ".sock") {
				continue
			}
			if info, err := entry.Info(); err == nil {
				sockets = append(sockets, socket{filepath.Join(dir, name), info.ModTime()})
			}
		}
	}
	slices.SortFunc(sockets, func(a, b socket) int { return cmp.Or(b.modified.Compare(a.modified), strings.Compare(a.path, b.path)) })
	var d net.Dialer
	for _, s := range sockets {
		if nc, err := d.DialContext(ctx, "unix", s.path); err == nil {
			return nc, nil
		}
	}
	return nil, ErrNotConnected
}

type conn struct {
	nc      net.Conn
	writeMu sync.Mutex
	// hello is written before ready closes, and never after.
	hello  Hello
	ready  chan struct{}
	closed chan struct{}

	mu      sync.Mutex
	pending map[string]chan incoming

	// describeMu is held while a description is sent, so a call's tool_use waits behind the description that a parallel
	// call for the same session is still sending.
	describeMu sync.Mutex
	// described holds the description each session last got on this connection.
	described map[string][]byte
}

func (cn *conn) isClosed() bool {
	select {
	case <-cn.closed:
		return true
	default:
		return false
	}
}

func (cn *conn) read(onStop func(string)) {
	defer close(cn.closed)
	defer cn.nc.Close()
	greeted := false
	for {
		frame, err := readFrame(cn.nc, maxFromExtension)
		if err != nil {
			return
		}
		var m incoming
		if json.Unmarshal(frame, &m) != nil {
			continue
		}
		switch m.Type {
		case "hello":
			// A later hello is a restarted extension, which comes with a new connection anyway.
			if !greeted {
				cn.hello, greeted = m.Hello, true
				close(cn.ready)
			}
		case "tool_result":
			cn.mu.Lock()
			answer := cn.pending[m.ID]
			cn.mu.Unlock()
			select {
			case answer <- m:
			default:
			}
		case "stop":
			if onStop != nil && m.Session != "" {
				go onStop(m.Session)
			}
		}
	}
}

func (cn *conn) write(msg []byte) error {
	cn.writeMu.Lock()
	defer cn.writeMu.Unlock()
	_ = cn.nc.SetWriteDeadline(time.Now().Add(writeTimeout))
	if err := writeFrame(cn.nc, msg); err != nil {
		_ = cn.nc.Close()
		return ErrClosed
	}
	return nil
}

// blobPart is the most of a file that one blob message carries: a multiple of 3, so that the parts' base64 joins into
// the file's, and small enough that a message stays under the browser's limit.
const blobPart = 384 << 10

// sendFiles sends each file of call id in parts, for the call that follows them. An empty file has one empty part, so
// that the extension counts every file.
func (cn *conn) sendFiles(id string, files [][]byte) error {
	for i, data := range files {
		for start := 0; start == 0 || start < len(data); start += blobPart {
			msg, err := marshal(blobMessage{Type: "blob", ID: id, File: i, Data: data[start:min(start+blobPart, len(data))]})
			if err != nil {
				return err
			}
			if err := cn.write(msg); err != nil {
				return err
			}
		}
	}
	return nil
}

// describe sends s's description when it differs from the one this connection last sent. Unless first is set, it
// sends nothing for a session the connection never described.
func (cn *conn) describe(s Session, first bool) error {
	msg, err := marshal(sessionMessage{Type: "session", Session: s})
	if err != nil {
		return err
	}
	cn.describeMu.Lock()
	defer cn.describeMu.Unlock()
	last, known := cn.described[s.ID]
	if !known && !first || bytes.Equal(last, msg) {
		return nil
	}
	if err := cn.write(msg); err != nil {
		return err
	}
	cn.described[s.ID] = msg
	return nil
}

func (cn *conn) forgetSession(session string) bool {
	cn.describeMu.Lock()
	defer cn.describeMu.Unlock()
	_, known := cn.described[session]
	delete(cn.described, session)
	return known
}

func (cn *conn) expect(id string) <-chan incoming {
	answer := make(chan incoming, 1)
	cn.mu.Lock()
	cn.pending[id] = answer
	cn.mu.Unlock()
	return answer
}

func (cn *conn) forget(id string) {
	cn.mu.Lock()
	delete(cn.pending, id)
	cn.mu.Unlock()
}
