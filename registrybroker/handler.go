// Package registrybroker serves fixed public registry and repository reads for an approved command.
package registrybroker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/parallelworks/foundation/problem"
)

const (
	maxConcurrent = 4
	maxRequests   = 256      // per command, including unsuccessful upstream reads
	maxMetadata   = 12 << 20 // npm's abbreviated metadata for react is 3 MB, for typescript 9 MB
	maxArtifact   = 16 << 20
	requestTime   = 30 * time.Second
)

type Handler struct {
	policy    Policy
	transport http.RoundTripper
	slots     chan struct{}
	requests  atomic.Int64
}

func New(policy Policy) *Handler {
	return &Handler{policy: policy, transport: directTransport(), slots: make(chan struct{}, maxConcurrent)}
}

func (h *Handler) CloseIdleConnections() {
	if t, ok := h.transport.(interface{ CloseIdleConnections() }); ok {
		t.CloseIdleConnections()
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fail := func(status int) {
		(&problem.Localizer{}).Write(w, r, problem.Status(status, http.StatusText(status)))
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		fail(http.StatusMethodNotAllowed)
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(r.Trailer) != 0 || (r.Body != nil && r.Body != http.NoBody) ||
		r.Header.Values("Upgrade") != nil || r.Header.Values("Authorization") != nil || r.Header.Values("Proxy-Authorization") != nil || r.Header.Values("Cookie") != nil {
		fail(http.StatusBadRequest)
		return
	}
	target, ok := h.policy.route(r.RequestURI)
	if !ok {
		fail(http.StatusForbidden)
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		fail(http.StatusTooManyRequests)
		return
	}
	if h.requests.Add(1) > maxRequests {
		fail(http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestTime)
	defer cancel()
	out, err := http.NewRequestWithContext(ctx, r.Method, target.url, nil)
	if err != nil {
		fail(http.StatusBadGateway)
		return
	}
	out.Header.Set("Accept", target.accept)
	out.Header.Set("Accept-Encoding", "identity")
	out.Header.Set("User-Agent", "pw-code-registry-broker")
	// RoundTrip makes exactly this request; it never follows a Location or consults a cookie jar.
	resp, err := h.transport.RoundTrip(out)
	if err != nil {
		fail(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden, http.StatusNotFound, http.StatusGone, http.StatusTooManyRequests:
		fail(resp.StatusCode)
		return
	default:
		fail(http.StatusBadGateway)
		return
	}
	limit := int64(maxMetadata)
	if target.mediaType == zipType || target.mediaType == tgzType {
		limit = maxArtifact
	}
	if resp.ContentLength > limit || len(resp.Header.Values("Content-Encoding")) != 0 {
		fail(http.StatusBadGateway)
		return
	}
	length := resp.ContentLength
	var body []byte
	if r.Method != http.MethodHead {
		// Don't send a 200 or a partial artifact until the bounded read completes.
		body, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || int64(len(body)) > limit || (length >= 0 && int64(len(body)) != length) {
			fail(http.StatusBadGateway)
			return
		}
		if target.mediaType == jsonType && !json.Valid(body) {
			fail(http.StatusBadGateway)
			return
		}
		length = int64(len(body))
	}
	if length >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	}
	w.Header().Set("Content-Type", target.mediaType)
	w.WriteHeader(http.StatusOK)
	if len(body) > 0 {
		_, _ = w.Write(body)
	}
}
