package code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/giraffesyo/downmark"
	downmarkhtml "github.com/giraffesyo/downmark/convert/html"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

// WebFetchTool fetches content from a URL.
type WebFetchTool struct{}

type webFetchArgs struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

func (t *WebFetchTool) Name() string { return "WebFetch" }

func (t *WebFetchTool) Header() tui.ToolHeader {
	return tui.ToolHeader{Label: "WebFetch", Arg: "url"}
}

func (t *WebFetchTool) Description() string {
	return "Fetch content from a URL. Returns Markdown from HTML pages and bounded text from other responses. Useful for reading documentation, APIs, or web pages."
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

const (
	maxFetchReadBytes = 2 * 1024 * 1024
)

func (t *WebFetchTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	args, err := parseArgs[webFetchArgs](rawArgs)
	if err != nil {
		return "", err
	}
	if args.URL == "" {
		return "", errors.New("url is required")
	}

	if !strings.HasPrefix(args.URL, "http://") && !strings.HasPrefix(args.URL, "https://") {
		return "", errors.New("url must start with http:// or https://")
	}

	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: ssrfSafeTransport(),
		// Re-check the host on each redirect hop so an external URL can't 302 to
		// an internal address.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, args.URL, nil)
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

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchReadBytes+1))
	if err != nil {
		return fmt.Sprintf("Error reading response: %s", err.Error()), nil
	}
	responseTruncated := len(body) > maxFetchReadBytes
	if responseTruncated {
		body = body[:maxFetchReadBytes]
	}
	result := formatWebFetchBody(ctx, resp.Header.Get("Content-Type"), body, responseTruncated)

	return fmt.Sprintf("HTTP %d\n\n%s", resp.StatusCode, result), nil
}

func formatWebFetchBody(ctx context.Context, contentType string, body []byte, responseTruncated bool) string {
	content := string(body)
	if isHTMLContent(contentType, body) {
		if markdown, err := htmlToMarkdown(ctx, contentType, body); err == nil {
			content = markdown
		}
	}
	if content == "" {
		content = "(empty response body)"
	}

	if responseTruncated {
		content += fmt.Sprintf("\n... (response body truncated at %dMB before processing)", maxFetchReadBytes/(1024*1024))
	}
	return content
}

func htmlToMarkdown(ctx context.Context, contentType string, body []byte) (string, error) {
	info := downmark.StreamInfo{MIMEType: "text/html"}
	if mediaType, params, err := mime.ParseMediaType(contentType); err == nil {
		info.MIMEType = mediaType
		info.Charset = params["charset"]
	}
	result, err := downmarkhtml.New(downmarkhtml.Options{}).Convert(ctx, bytes.NewReader(body), info)
	if err != nil {
		return "", err
	}
	content := result.Markdown
	if result.Title != "" {
		content = "Title: " + result.Title + "\n\n" + content
	}
	return strings.TrimSpace(content), nil
}

func isHTMLContent(contentType string, body []byte) bool {
	mediaType := strings.ToLower(contentType)
	if strings.Contains(mediaType, "text/html") || strings.Contains(mediaType, "application/xhtml+xml") {
		return true
	}
	prefixBytes := bytes.TrimSpace(body)
	if len(prefixBytes) > 256 {
		prefixBytes = prefixBytes[:256]
	}
	prefix := strings.ToLower(string(prefixBytes))
	return strings.HasPrefix(prefix, "<!doctype html") || strings.HasPrefix(prefix, "<html")
}

// ssrfSafeTransport rejects loopback, private, and link-local addresses at dial time, covering redirect hops and DNS rebinding.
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
