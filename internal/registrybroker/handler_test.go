package registrybroker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mockHandler(f roundTripFunc) *Handler {
	h := New(Policy{Registries: true, GitHub: true})
	h.transport = f
	return h
}

func response(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body))}
}

func TestHandlerSanitizesBothDirections(t *testing.T) {
	const body = `{"name":"widget"}`
	h := mockHandler(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://registry.npmjs.org/@org%2fwidget" || r.Host != "registry.npmjs.org" || r.Body != nil || r.Method != http.MethodGet {
			t.Fatalf("unexpected upstream request: %+v", r)
		}
		want := http.Header{"Accept": {"application/vnd.npm.install-v1+json"}, "Accept-Encoding": {"identity"}, "User-Agent": {"pw-code-registry-broker"}}
		if !reflect.DeepEqual(r.Header, want) {
			t.Fatalf("upstream headers = %v; want %v", r.Header, want)
		}
		if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > requestTime {
			t.Fatal("unbounded upstream request")
		}
		resp := response(body)
		resp.Header = http.Header{"Set-Cookie": {"upstream=1"}, "Link": {"<https://example.org/next>"}, "Content-Type": {"text/html"}, "Server": {"fixture"}}
		resp.Trailer = http.Header{"X-Note": {"fixture"}}
		return resp, nil
	})
	in := httptest.NewRequestWithContext(t.Context(), "GET", "/npm/@org%2Fwidget", nil)
	in.Host = "client.example"
	in.Header = http.Header{"Accept": {"text/plain"}, "X-Note": {"client"}, "Forwarded": {"for=client.example"}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, in)
	want := http.Header{"Cache-Control": {"no-store"}, "X-Content-Type-Options": {"nosniff"}, "Content-Length": {"17"}, "Content-Type": {jsonType}}
	if w.Code != 200 || w.Body.String() != body || !reflect.DeepEqual(w.Header(), want) {
		t.Fatalf("unexpected downstream response: %d %v %s", w.Code, w.Header(), w.Body)
	}
}

func TestHandlerRejectsBeforeDispatch(t *testing.T) {
	h := mockHandler(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected outbound attempt"); return nil, nil })
	for _, tc := range []struct {
		method, path, header string
		body                 io.Reader
		status               int
	}{
		{"POST", "/npm/widget", "", nil, 405}, {"CONNECT", "example.org:443", "", nil, 405},
		{"GET", "/npm/widget", "", strings.NewReader("body"), 400}, {"GET", "/npm/widget", "Cookie", nil, 400},
		{"GET", "/npm/widget", "Authorization", nil, 400}, {"GET", "/npm/widget", "Upgrade", nil, 400},
		{"HEAD", "/npm/widget", "Proxy-Authorization", nil, 400}, {"GET", "https://example.org/npm/widget", "", nil, 403},
	} {
		r := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, tc.body)
		if tc.header != "" {
			r.Header.Set(tc.header, "fixture")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%s %s %s: got %d; want %d", tc.method, tc.path, tc.header, w.Code, tc.status)
		}
	}
}

// A refusal says what it was in the reader's language, with the words it has always had.
func TestRefusalWording(t *testing.T) {
	h := mockHandler(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected outbound attempt"); return nil, nil })
	for _, tc := range []struct{ language, detail string }{
		{"", "Forbidden"},
		{"ja", "この操作を行う権限がありません。"},
	} {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "https://example.org/npm/widget", nil)
		if tc.language != "" {
			r.Header.Set("Accept-Language", tc.language)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var got struct {
			Status int    `json:"status"`
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if w.Code != 403 || got.Status != 403 || got.Detail != tc.detail || w.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("Accept-Language %q: %d %v %s", tc.language, w.Code, w.Header(), w.Body)
		}
	}
}

func TestUnusableUpstreamResponses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*http.Response)
		want   int
	}{
		{"not found", func(r *http.Response) { r.StatusCode = 404 }, 404},
		{"busy", func(r *http.Response) { r.StatusCode = 429 }, 429},
		{"redirect", func(r *http.Response) { r.StatusCode = 302; r.Header.Set("Location", "https://example.org/next") }, 502},
		{"wrong status", func(r *http.Response) { r.StatusCode = 206 }, 502},
		{"encoded", func(r *http.Response) { r.Header.Set("Content-Encoding", "gzip") }, 502},
		{"malformed metadata", func(*http.Response) {}, 502},
		{"short body", func(r *http.Response) { r.ContentLength++ }, 502},
		{"read failure", func(r *http.Response) { r.Body = io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF)) }, 502},
		{"declared size", func(r *http.Response) { r.ContentLength = maxMetadata + 1 }, 502},
		{"unknown size", func(r *http.Response) {
			r.ContentLength = -1
			r.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", maxMetadata+1)))
		}, 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			h := mockHandler(func(*http.Request) (*http.Response, error) {
				calls++
				r := response("upstream fixture")
				tc.change(r)
				return r, nil
			})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/npm/widget", nil))
			if calls != 1 || w.Code != tc.want || w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), "upstream fixture") {
				t.Fatalf("calls=%d; response %d %v %s", calls, w.Code, w.Header(), w.Body)
			}
		})
	}
}

func TestArchiveGetsLargerBudgetThanMetadata(t *testing.T) {
	const archive = "/npm/widget/-/widget-1.0.0.tgz"
	body := strings.Repeat("fixture data", maxMetadata/12+1)
	length := int64(len(body))
	h := mockHandler(func(*http.Request) (*http.Response, error) {
		r := response(body)
		r.ContentLength = length
		return r, nil
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", archive, nil))
	if w.Code != 200 || w.Header().Get("Content-Type") != tgzType || w.Body.String() != body {
		t.Errorf("unexpected artifact status %d or content", w.Code)
	}
	length = maxArtifact + 1
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", archive, nil))
	if w.Code != 502 {
		t.Errorf("over archive limit: status %d", w.Code)
	}
}

func TestHeadAndRequestBudget(t *testing.T) {
	calls := 0
	h := mockHandler(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodHead {
			t.Errorf("method = %s", r.Method)
		}
		resp := response("unused fixture")
		resp.Body = io.NopCloser(iotest.ErrReader(errors.New("HEAD body read")))
		return resp, nil
	})
	h.requests.Store(maxRequests - 1)
	r := httptest.NewRequestWithContext(t.Context(), "HEAD", "/go/example.org/pkg/@v/v1.0.0.zip", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "14" || w.Header().Get("Content-Type") != zipType {
		t.Fatalf("bad HEAD: %d %v %s", w.Code, w.Header(), w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 429 || calls != 1 {
		t.Fatalf("after budget: status %d, calls %d", w.Code, calls)
	}
}

func TestConcurrencyAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{}, maxConcurrent)
	done := make(chan int, maxConcurrent)
	h := mockHandler(func(r *http.Request) (*http.Response, error) {
		started <- struct{}{}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	for range maxConcurrent {
		go func() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/npm/widget", nil))
			done <- w.Code
		}()
	}
	for range maxConcurrent {
		<-started
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/npm/widget", nil))
	if w.Code != 429 {
		t.Errorf("over limit: %d", w.Code)
	}
	cancel()
	for range maxConcurrent {
		if status := <-done; status != 502 {
			t.Errorf("after cancel: %d", status)
		}
	}
}

func TestDirectTransportAndDialPolicy(t *testing.T) {
	tr := directTransport()
	if tr.Proxy != nil || tr.TLSClientConfig == nil || tr.TLSClientConfig.InsecureSkipVerify || tr.TLSClientConfig.ServerName != "" || !tr.DisableCompression || tr.MaxResponseHeaderBytes <= 0 || tr.DialContext == nil {
		t.Fatal("transport must be direct, bounded and verify the destination certificate")
	}
	control := directDialer().Control
	for _, addr := range []string{"0.0.0.1:443", "127.0.0.1:443", "10.0.0.1:443", "100.64.0.1:443", "192.0.2.1:443", "169.254.169.254:443", "[::1]:443", "[::ffff:192.168.0.1]:443", "[64:ff9b::1]:443", "[fc00::1]:443", "[fe80::1%en0]:443", "[2002::1]:443", "[2001:db8::1]:443"} {
		if err := control("tcp", addr, nil); err == nil {
			t.Errorf("allowed %s", addr)
		}
	}
	if err := control("tcp", "1.1.1.1:443", nil); err != nil {
		t.Errorf("refused public IP: %v", err)
	}
	if err := requirePublicIP(netip.Addr{}); err == nil {
		t.Error("accepted missing IP")
	}
}
