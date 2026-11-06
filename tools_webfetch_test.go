package code

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/settings"
)

func fetchURL(t *testing.T, url string) string {
	t.Helper()

	args, err := json.Marshal(webFetchArgs{URL: url})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	out, err := (&WebFetchTool{}).Execute(t.Context(), json.RawMessage(args))
	if err != nil {
		return err.Error()
	}
	return out
}

// A fetch of an internal address must be refused by the SSRF-safe dialer.
func TestWebFetchBlocksInternalAddress(t *testing.T) {
	setTestHome(t)
	for _, url := range []string{
		"http://169.254.169.254/latest/meta-data/", // cloud metadata
		"http://10.1.2.3/",
		"http://[::1]/",
		"http://100.64.0.1/",         // CGNAT
		"http://[::ffff:127.0.0.1]/", // IPv4-mapped loopback
		"http://[64:ff9b::a9fe:a9fe]/",
	} {
		t.Run(url, func(t *testing.T) {
			if got := fetchURL(t, url); !strings.Contains(got, "non-public address") {
				t.Errorf("expected %s to be refused, got: %s", url, got)
			}
		})
	}
}

// The address is resolved inside the dial, so a hostname pointing at an
// internal address is refused even though the URL carries no literal IP. A
// listener is running, so reaching it would produce a response rather than a
// connection error.
func TestWebFetchBlocksHostnameResolvingToInternalAddress(t *testing.T) {
	setTestHome(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("reached the internal listener"))
	}))
	t.Cleanup(server.Close)

	_, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatalf("split server address: %v", err)
	}

	got := fetchURL(t, "http://localhost:"+port+"/")
	if strings.Contains(got, "reached the internal listener") {
		t.Fatalf("fetched an internal listener through a hostname: %s", got)
	}
	if !strings.Contains(got, "non-public address") {
		t.Errorf("expected the hostname fetch to be refused, got: %s", got)
	}
}

// A stop fails the call out of band, so the record reads as the user's interruption rather than a fetch error.
func TestWebFetchStoppedReturnsTheCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out, err := (&WebFetchTool{}).Execute(ctx, json.RawMessage(`{"url":"https://example.com/"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute = %q, %v; want context.Canceled", out, err)
	}
}

// netguard's tests cover what a proxied fetch refuses; this checks the tool reads the proxy at all.
func TestWebFetchUsesTheEnvironmentProxy(t *testing.T) {
	setTestHome(t)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("answered by the proxy"))
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	if got := fetchURL(t, "http://203.0.113.10/page"); !strings.Contains(got, "answered by the proxy") {
		t.Errorf("expected the fetch to go through the proxy, got: %s", got)
	}
}

func TestWebFetchReachesAnAllowedPrivateNetwork(t *testing.T) {
	home := setTestHome(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("reached the allowed listener"))
	}))
	t.Cleanup(server.Close)
	writeUserSettings(t, home, map[string]any{"webFetchAllowedPrivateNetworks": []string{"127.0.0.0/8", "not-a-range"}})

	if got := fetchURL(t, server.URL+"/"); !strings.Contains(got, "reached the allowed listener") {
		t.Errorf("expected the allowed range to be fetched, got: %s", got)
	}
	if got := fetchURL(t, "http://10.1.2.3/"); !strings.Contains(got, "non-public address") {
		t.Errorf("expected an address outside the allowed range to be refused, got: %s", got)
	}
}

// A repository's settings must not open private networks, so only the user's own file is read.
func TestWebFetchAllowedPrivateNetworksComeOnlyFromTheUserFile(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	writeUserSettings(t, home, map[string]any{"webFetchAllowedPrivateNetworks": []string{"198.18.0.0/15", "10.0.0.5", "not-a-range"}})
	project := settings.ProjectSettingsPath(ws, "settings.json")
	writeJSON(t, project, map[string]any{"webFetchAllowedPrivateNetworks": []string{"10.0.0.0/8"}})
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))

	var invalid, ignored int
	for _, w := range settingsParseWarnings(ws) {
		switch {
		case strings.Contains(w.Message, `"not-a-range" is skipped`):
			invalid++
		case w.Source == project && strings.Contains(w.Message, "webFetchAllowedPrivateNetworks is ignored here"):
			ignored++
		case strings.Contains(w.Message, "webFetchAllowedPrivateNetworks"):
			t.Errorf("unexpected warning from %s: %s", w.Source, w.Message)
		}
	}
	if invalid != 1 || ignored != 1 {
		t.Errorf("want one warning for the invalid entry and one for the workspace file, got %d and %d: %+v", invalid, ignored, settingsParseWarnings(ws))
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

func TestWebFetchStopsARedirectToADeniedHost(t *testing.T) {
	engine := permissions.NewEngine(permissions.ModeBypass, nil)
	engine.SetRules([]permissions.Rule{{Raw: "WebFetch(domain:evil.example)", Kind: permissions.KindDeny}})
	tool := &WebFetchTool{engine: engine}
	for target, denied := range map[string]bool{
		"https://evil.example/x": true,
		"https://docs.example/x": false,
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err := tool.checkRedirect(req, nil); (err != nil) != denied {
			t.Errorf("redirect to %s: err = %v, want denied %v", target, err, denied)
		}
	}
}
