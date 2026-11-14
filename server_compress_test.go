package code

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/httpheaders"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// wireClient neither asks for compression nor undoes it, so a reply reads as it crossed the wire.
var wireClient = &http.Client{Transport: &http.Transport{DisableCompression: true}}

// wireGet is a GET's reply as sent: its Content-Encoding, the bytes on the wire, and the body they hold.
func wireGet(tb testing.TB, url string, remote, acceptGzip bool) (encoding string, wire, body []byte) {
	tb.Helper()
	req, err := http.NewRequestWithContext(tb.Context(), http.MethodGet, url, nil)
	if err != nil {
		tb.Fatal(err)
	}
	if remote {
		req.Header.Set(httpheaders.UserHeader, "owner")
	}
	if acceptGzip {
		req.Header.Set("Accept-Encoding", "gzip")
	}
	resp, err := wireClient.Do(req)
	if err != nil {
		tb.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		tb.Fatalf("GET %s: %d", url, resp.StatusCode)
	}
	wire, err = io.ReadAll(resp.Body)
	if err != nil {
		tb.Fatal(err)
	}
	encoding = resp.Header.Get("Content-Encoding")
	if encoding != "gzip" {
		return encoding, wire, wire
	}
	zr, err := gzip.NewReader(bytes.NewReader(wire))
	if err != nil {
		tb.Fatal(err)
	}
	if body, err = io.ReadAll(zr); err != nil {
		tb.Fatal(err)
	}
	return encoding, wire, body
}

// workedSession records a session that read this package's sources, call by call, as a
// transcript of real work holds them: code, in results of every size.
func workedSession(tb testing.TB, s *appServer, calls int) string {
	tb.Helper()
	sources, err := filepath.Glob("*.go")
	if err != nil || len(sources) == 0 {
		tb.Fatalf("no sources to read: %v", err)
	}
	id := NewSessionId()
	if _, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: tb.TempDir(), Model: "o:p/m", RemoteControl: new(true)}, false, false); err != nil {
		tb.Fatal(err)
	}
	record := s.get(id).agent.appendMessage
	record(parallelworks.ChatMessage{Role: "user", Content: "Read the daemon's sources and say how a session is listed."})
	for i := range calls {
		path := sources[i%len(sources)]
		source, err := os.ReadFile(path)
		if err != nil {
			tb.Fatal(err)
		}
		// A read is capped; most results are a screen or two.
		source = source[:min(len(source), 6<<10)]
		call := fmt.Sprintf("call_%d", i)
		record(parallelworks.ChatMessage{
			Role:    "assistant",
			Content: fmt.Sprintf("Reading %s next.", path),
			ToolCalls: []parallelworks.ToolCall{{
				ID:       &call,
				Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: fmt.Sprintf(`{"path":%q}`, path)},
			}},
		})
		record(parallelworks.ChatMessage{Role: "tool", ToolCallID: &call, Content: string(source)})
	}
	record(parallelworks.ChatMessage{Role: "assistant", Content: "A session is listed from its transcript's header and its lease."})
	return id
}

func TestRepliesToThePlatformAreCompressed(t *testing.T) {
	s, srv := newTestServer(t)
	id := workedSession(t, s, 12)
	transcript := srv.URL + "/v1/sessions/" + id

	_, _, plain := wireGet(t, transcript, true, false)
	encoding, wire, body := wireGet(t, transcript, true, true)
	if encoding != "gzip" {
		t.Fatalf("a transcript the platform asked to have compressed: Content-Encoding %q, want gzip", encoding)
	}
	if !bytes.Equal(body, plain) {
		t.Fatal("the compressed transcript does not hold what the plain one does")
	}
	if len(wire)*2 > len(body) {
		t.Fatalf("the transcript crossed as %d bytes of %d, want under half", len(wire), len(body))
	}

	if encoding, _, _ := wireGet(t, srv.URL+"/v1/sessions", true, true); encoding != "gzip" {
		t.Fatalf("the session list for the platform: Content-Encoding %q, want gzip", encoding)
	}
	if encoding, _, _ := wireGet(t, transcript, true, false); encoding != "" {
		t.Fatalf("a reader that did not ask for compression got Content-Encoding %q", encoding)
	}
	// A window on this machine reads the socket, where compressing only costs it time.
	if encoding, _, _ := wireGet(t, transcript, false, true); encoding != "" {
		t.Fatalf("a reader on this machine got Content-Encoding %q", encoding)
	}
}

// A daemon handing its sessions over relays a reply from the one that holds the session, which
// compressed it already.
func TestARelayedReplyIsNotCompressedTwice(t *testing.T) {
	var sent bytes.Buffer
	zw := gzip.NewWriter(&sent)
	_, _ = zw.Write(bytes.Repeat([]byte(`{"kind":"tool_result"}`), 4096))
	_ = zw.Close()
	relay := compressRemote(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(sent.Bytes())
	}))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/sessions/x", nil)
	req.Header.Set(httpheaders.UserHeader, "owner")
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	relay.ServeHTTP(rec, req)
	if !bytes.Equal(rec.Body.Bytes(), sent.Bytes()) {
		t.Fatalf("the relayed reply crossed as %d bytes, want the %d it arrived as", rec.Body.Len(), sent.Len())
	}
}

// What the platform downloads over the machine's tunnel: a transcript when a session is opened,
// and the list of sessions every few seconds while a list of them is on screen.
func BenchmarkRepliesToThePlatform(b *testing.B) {
	s, srv := newTestServer(b)
	transcript := workedSession(b, s, 400)
	for range 199 {
		workedSession(b, s, 1)
	}
	for _, reply := range []struct{ name, path string }{
		{"transcript", "/v1/sessions/" + transcript},
		{"list", "/v1/sessions"},
	} {
		b.Run(reply.name, func(b *testing.B) {
			var wire, body int
			for b.Loop() {
				_, sent, held := wireGet(b, srv.URL+reply.path, true, true)
				wire, body = len(sent), len(held)
			}
			b.ReportMetric(float64(wire), "wire-bytes")
			b.ReportMetric(float64(body), "body-bytes")
		})
	}
}
