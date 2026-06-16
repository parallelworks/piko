package code

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// WebFetchTool fetches content from a URL.
type WebFetchTool struct{}

type webFetchArgs struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

func (t *WebFetchTool) Name() string { return "WebFetch" }

func (t *WebFetchTool) Description() string {
	return "Fetch content from a URL. Returns the response body as text. Useful for reading documentation, APIs, or web pages."
}

func (t *WebFetchTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url": map[string]any{
				"type":        "string",
				"description": "The URL to fetch",
			},
			"headers": map[string]any{
				"type":        "object",
				"description": "Optional HTTP headers to include in the request",
			},
		},
		"required": []string{"url"},
	}
}

const maxFetchBytes = 200 * 1024 // 200KB

func (t *WebFetchTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[webFetchArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.URL == "" {
		return "", fmt.Errorf("url is required")
	}

	if !strings.HasPrefix(args.URL, "http://") && !strings.HasPrefix(args.URL, "https://") {
		return "", fmt.Errorf("url must start with http:// or https://")
	}

	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: ssrfSafeTransport(),
		// Re-check the host on each redirect hop so an external URL can't 302 to
		// an internal address.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			return nil
		},
	}

	req, err := http.NewRequestWithContext(ctx, "GET", args.URL, nil)
	if err != nil {
		return "", fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("User-Agent", "pw-code/1.0")
	for k, v := range args.Headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Sprintf("Error fetching URL: %s", err.Error()), nil
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return fmt.Sprintf("HTTP %d: %s", resp.StatusCode, resp.Status), nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBytes))
	if err != nil {
		return fmt.Sprintf("Error reading response: %s", err.Error()), nil
	}

	result := string(body)
	if len(body) >= maxFetchBytes {
		result += "\n... (response truncated at 200KB)"
	}

	return fmt.Sprintf("HTTP %d\n\n%s", resp.StatusCode, result), nil
}

// ssrfSafeTransport returns an http.Transport whose dialer rejects connections to
// loopback, private, link-local (incl. the 169.254.169.254 cloud-metadata
// endpoint), and unspecified addresses. Checking the resolved IP at dial time —
// rather than just parsing the hostname — covers redirect hops and defeats a
// hostname that resolves to an internal IP.
func ssrfSafeTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	return &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if isDisallowedIP(ip) {
					return nil, fmt.Errorf("refusing to connect to non-public address %s", ip)
				}
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}
}

// isDisallowedIP reports whether ip is an internal/non-public address a fetch
// must not reach.
func isDisallowedIP(ip net.IP) bool {
	return ip.IsLoopback() ||
		ip.IsPrivate() || // RFC1918 + IPv6 ULA (fc00::/7)
		ip.IsLinkLocalUnicast() || // 169.254.0.0/16 (metadata), fe80::/10
		ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified()
}
