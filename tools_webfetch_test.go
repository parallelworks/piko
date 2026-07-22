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

func TestFormatWebFetchBodyConvertsHTMLToMarkdown(t *testing.T) {
	body := []byte(`<!doctype html><html><head><title>Agent docs</title><style>.hidden{display:none}</style><script>window.secret = "noise"</script></head><body><main><h1>Skills</h1><p>Install a <a href="https://example.com/skill">skill</a>, then run <code>pw code</code>.</p><div hidden>hidden attribute</div><div aria-hidden="true">aria hidden</div><template>template content</template><svg><text>svg content</text></svg><noscript>enable scripts</noscript></main></body></html>`)

	got := formatWebFetchBody(t.Context(), "text/html; charset=utf-8", body, false)
	for _, want := range []string{"Title: Agent docs", "# Skills", "[skill](https://example.com/skill)", "`pw code`"} {
		if !strings.Contains(got, want) {
			t.Errorf("formatted HTML missing %q: %q", want, got)
		}
	}
	for _, unwanted := range []string{"window.secret", "display:none", "hidden attribute", "aria hidden", "template content", "svg content", "enable scripts"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("formatted HTML retained hidden content %q: %q", unwanted, got)
		}
	}
}

func TestFormatWebFetchBodyReportsTruncatedResponse(t *testing.T) {
	body := []byte(strings.Repeat("é", maxWebFetchOutputBytes))

	got := formatWebFetchBody(t.Context(), "text/plain", body, true)
	if !strings.Contains(got, "response body truncated at 2MB before processing") {
		t.Errorf("missing response truncation notice: %.100q", got)
	}
	if len(got) <= maxWebFetchOutputBytes {
		t.Errorf("formatting discarded content before the shared tool-output boundary: %d bytes", len(got))
	}
}
