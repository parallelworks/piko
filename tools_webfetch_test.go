package code

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
)

func TestIsDisallowedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "::1", // loopback
		"10.1.2.3", "192.168.0.1", "172.16.0.1", // private
		"169.254.169.254", // cloud metadata (link-local)
		"fe80::1",         // link-local v6
		"fc00::1",         // unique-local v6
		"0.0.0.0",         // unspecified
	}
	for _, s := range blocked {
		if !isDisallowedIP(net.ParseIP(s)) {
			t.Errorf("expected %s to be disallowed", s)
		}
	}
	allowed := []string{"8.8.8.8", "1.1.1.1", "93.184.216.34"}
	for _, s := range allowed {
		if isDisallowedIP(net.ParseIP(s)) {
			t.Errorf("expected %s to be allowed", s)
		}
	}
}

// A fetch of an internal address must be refused by the SSRF-safe dialer.
func TestWebFetchBlocksInternalAddress(t *testing.T) {
	tool := &WebFetchTool{}
	out, err := tool.Execute(t.Context(), json.RawMessage(`{"url":"http://169.254.169.254/latest/meta-data/"}`))
	if err != nil {
		// A returned error is also an acceptable refusal.
		if !strings.Contains(err.Error(), "non-public") {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	if !strings.Contains(out, "non-public") && !strings.Contains(out, "Error fetching") {
		t.Errorf("expected the metadata fetch to be refused, got: %s", out)
	}
}
