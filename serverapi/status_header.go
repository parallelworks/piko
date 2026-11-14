package serverapi

import (
	"encoding/base64"
	"encoding/json"
)

// StatusHeader carries the daemon's Status on its answer to a remote listing of its sessions, so
// the platform reads both in one round trip over the machine's tunnel. A daemon that predates it
// sends none, and is asked for its status.
const StatusHeader = "X-PW-Daemon-Status"

// EncodeStatusHeader is s as a StatusHeader value.
func EncodeStatusHeader(s Status) string {
	data, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(data)
}

// DecodeStatusHeader is the Status a StatusHeader value holds, and whether it holds one.
func DecodeStatusHeader(value string) (Status, bool) {
	if value == "" {
		return Status{}, false
	}
	data, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return Status{}, false
	}
	var s Status
	if json.Unmarshal(data, &s) != nil {
		return Status{}, false
	}
	return s, true
}
