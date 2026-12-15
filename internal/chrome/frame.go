// Package chrome connects piko to the Parallel Works browser extension through the native messaging host, the
// helper, that the browser starts for it.
//
// The extension and piko daemons exchange JSON objects, each with a "type", in native messaging frames: a uint32
// length in native byte order, then that many bytes. The helper relays them between the browser, on its stdin and
// stdout, and the daemons connected to its socket. Its own first message, {"type":"helper","version":V}, tells the
// extension that it runs and which build it is. It reads only two fields:
//   - "type": the extension's latest "hello", which describes the browser, goes to each daemon when it connects.
//   - "client": the helper sets it on each message from a daemon, to a number for that daemon's connection. A message
//     from the extension that has one goes to that daemon only, and the others go to every daemon. When a daemon
//     disconnects, the extension gets {"type":"client_closed","client":N}.
package chrome

import (
	"encoding/binary"
	"fmt"
	"io"
)

const (
	// hostName is the native messaging host the extension connects to.
	hostName = "com.parallelworks.piko"
	// extensionID must match the key in the extension's manifest.json.
	extensionID = "afgojbiopafdclcbddngejidjipcdnko"
	// The browser closes the port on a message from the helper larger than this.
	maxToExtension = 1 << 20
	// The browser sends the helper messages up to this size.
	maxFromExtension = 64 << 20
)

// readFrame refuses a frame longer than limit before reading it.
func readFrame(r io.Reader, limit uint32) ([]byte, error) {
	var size uint32
	if err := binary.Read(r, binary.NativeEndian, &size); err != nil {
		return nil, err
	}
	if size > limit {
		return nil, fmt.Errorf("a %d-byte message exceeds the %d-byte limit", size, limit)
	}
	msg := make([]byte, size)
	if _, err := io.ReadFull(r, msg); err != nil {
		return nil, err
	}
	return msg, nil
}

// writeFrame writes the frame in one call, so writers that share w under a lock never interleave.
func writeFrame(w io.Writer, msg []byte) error {
	frame := make([]byte, 4+len(msg))
	binary.NativeEndian.PutUint32(frame, uint32(len(msg)))
	copy(frame[4:], msg)
	_, err := w.Write(frame)
	return err
}
