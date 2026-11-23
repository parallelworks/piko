package serverapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// DaemonSocket is where a machine's daemon listens, as `pw code daemon ensure` reports it. A bridge on the machine
// relays to the daemon on Socket only while it reports ProtocolVersion, the protocol the pw that checked it speaks.
type DaemonSocket struct {
	Socket          string `json:"socket"`
	ProtocolVersion int    `json:"protocolVersion"`
}

// DaemonBusy is what `pw code daemon busy` prints: whether a daemon on the machine is still working. A machine whose
// daemon is not running is not busy.
type DaemonBusy struct {
	Busy bool `json:"busy"`
}

// ProbeStatus asks the daemon on conn for its status, and leaves conn ready for the requests after it, so a bridge
// checks the connection it relays rather than one a daemon restart could have replaced.
func ProbeStatus(ctx context.Context, conn net.Conn) (Status, error) {
	var status Status
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return status, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://daemon/v1/status", nil)
	if err != nil {
		return status, err
	}
	if err := req.Write(conn); err != nil {
		return status, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return status, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return status, fmt.Errorf("daemon status: %s", resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		return status, err
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return status, err
	}
	if resp.Close {
		return status, errors.New("daemon closed the status connection")
	}
	return status, conn.SetDeadline(time.Time{})
}
