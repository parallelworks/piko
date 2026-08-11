package code

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// encodeDNSName renders host as a sequence of length-prefixed DNS labels.
func encodeDNSName(host string) []byte {
	var out []byte
	for label := range strings.SplitSeq(strings.TrimSuffix(host, "."), ".") {
		out = append(out, byte(len(label)))
		out = append(out, label...)
	}
	return append(out, 0)
}

// answerDNS builds a reply to query. A-record questions for want get first on
// the opening query and rest on every one after; everything else gets an empty
// NOERROR so the resolver falls back to the A record.
func answerDNS(query, want []byte, first, rest net.IP, aQueries *atomic.Int32) []byte {
	if len(query) < 12 {
		return nil
	}
	end := 12
	for end < len(query) && query[end] != 0 {
		end += int(query[end]) + 1
	}
	if end+5 > len(query) {
		return nil
	}
	name := query[12 : end+1]
	qtype := binary.BigEndian.Uint16(query[end+1 : end+3])

	reply := []byte{query[0], query[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}
	reply = append(reply, query[12:end+5]...)
	if qtype != 1 || !bytes.Equal(name, want) {
		return reply
	}

	ip := rest
	if aQueries.Add(1) == 1 {
		ip = first
	}
	reply[7] = 1
	reply = append(reply, 0xC0, 0x0C, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4)
	return append(reply, ip.To4()...)
}

// startRebindDNS runs a resolver that changes its answer between queries, the
// way a rebinding attacker's nameserver does.
func startRebindDNS(t *testing.T, host string, first, rest net.IP, aQueries *atomic.Int32) *net.Resolver {
	t.Helper()

	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	t.Cleanup(func() { conn.Close() })

	want := encodeDNSName(host)
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if reply := answerDNS(buf[:n], want, first, rest, aQueries); reply != nil {
				_, _ = conn.WriteToUDP(reply, from)
			}
		}
	}()

	serverAddr := conn.LocalAddr().String()
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "udp", serverAddr)
		},
	}
}

// A guard that validates one lookup and then dials the hostname again resolves
// twice, and the second answer is the attacker's internal target. The first
// answer is public so validation passes; only the address actually connected
// to can catch it.
func TestGuardedTransportRefusesRebindingAnswer(t *testing.T) {
	const host = "rebind.invalid"

	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("SENTINEL-INTERNAL-ONLY"))
	}))
	t.Cleanup(listener.Close)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(listener.URL, "http://"))
	if err != nil {
		t.Fatalf("split listener address: %v", err)
	}

	var aQueries atomic.Int32
	resolver := startRebindDNS(t, host, net.IPv4(240, 0, 0, 1), net.IPv4(127, 0, 0, 1), &aQueries)

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+":"+port+"/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	resp, err := (&http.Client{Transport: guardedTransport(resolver)}).Do(req)
	if err == nil {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("rebinding reached the internal listener after %d A queries: %s", aQueries.Load(), body)
	}
	if n := aQueries.Load(); n != 1 {
		t.Errorf("resolved %d times; a second lookup is the rebinding window", n)
	}
}
