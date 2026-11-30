package serverapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStatusFromOlderDaemonHasNoKnownShellSandbox(t *testing.T) {
	var old CommandResponse
	if err := json.Unmarshal([]byte(`{"output":"Permissions: auto\n","note":"another note"}`), &old); err != nil {
		t.Fatal(err)
	}
	if got := old.WithSandboxStatus("usage"); got != old {
		t.Errorf("another command changed: %+v", got)
	}
	got := old.WithSandboxStatus("/status")
	if got.ShellSandboxDefault != "unknown (not reported by this daemon)" || got.Output != old.Output+ShellSandboxStatusLabel+got.ShellSandboxDefault+"\n" || !strings.HasSuffix(got.Text(), old.Note) {
		t.Errorf("old status = %+v", got)
	}
	if twice := got.WithSandboxStatus("status"); twice != got {
		t.Errorf("second reader changed status: %+v", twice)
	}
	known := CommandResponse{Output: "daemon text", ShellSandboxDefault: "off"}
	if got := known.WithSandboxStatus("status"); got != known {
		t.Errorf("daemon report changed: %+v", got)
	}
}
