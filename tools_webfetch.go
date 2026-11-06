package code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/giraffesyo/downmark"
	downmarkhtml "github.com/giraffesyo/downmark/convert/html"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/netguard"
)

// WebFetchTool fetches content from a URL.
type WebFetchTool struct {
	engine *permissions.Engine
}

type webFetchArgs struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

func (t *WebFetchTool) Name() string { return "WebFetch" }

func (t *WebFetchTool) detachesOnSendNow() bool { return true }

func (t *WebFetchTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "WebFetch", Arg: "url"}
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

// checkRedirect stops a redirect to a host a deny rule names, since the registry checks only the requested URL.
func (t *WebFetchTool) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if t.engine == nil {
		return nil
	}
	hop, _ := json.Marshal(webFetchArgs{URL: req.URL.String()})
	if reason, denied := t.engine.Denylist().Denies(t.Name(), hop); denied {
		return errors.New(reason)
	}
	return nil
}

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
		Timeout:       30 * time.Second,
		Transport:     netguard.ProxyGuardedTransportWith(nil, allowPrivateNetworks(userLevelSettings().WebFetchAllowedPrivateNetworks)),
		CheckRedirect: t.checkRedirect,
	}
	defer client.CloseIdleConnections()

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
		if ctx.Err() != nil {
			return "", err
		}
		return fmt.Sprintf("Error fetching URL: %s", err.Error()), nil
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return fmt.Sprintf("HTTP %d: %s", resp.StatusCode, resp.Status), nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchReadBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return fmt.Sprintf("Error reading response: %s", err.Error()), nil
	}
	responseTruncated := len(body) > maxFetchReadBytes
	if responseTruncated {
		body = body[:maxFetchReadBytes]
	}
	result := formatWebFetchBody(ctx, resp.Header.Get("Content-Type"), body, responseTruncated)

	return fmt.Sprintf("HTTP %d\n\n%s", resp.StatusCode, result), nil
}

// allowPrivateNetworks is netguard.RequirePublic except for the ranges in entries.
func allowPrivateNetworks(entries []string) func(netip.Addr) error {
	var allowed []netip.Prefix
	for _, entry := range entries {
		if prefix, ok := parsePrivateNetwork(entry); ok {
			allowed = append(allowed, prefix)
		}
	}
	return func(ip netip.Addr) error {
		if slices.ContainsFunc(allowed, func(prefix netip.Prefix) bool { return prefix.Contains(ip) }) {
			return nil
		}
		return netguard.RequirePublic(ip)
	}
}

// parsePrivateNetwork reads one webFetchAllowedPrivateNetworks entry, an IP address or a CIDR range.
func parsePrivateNetwork(entry string) (netip.Prefix, bool) {
	entry = strings.TrimSpace(entry)
	if prefix, err := netip.ParsePrefix(entry); err == nil {
		return prefix.Masked(), true
	}
	if addr, err := netip.ParseAddr(entry); err == nil && addr.Zone() == "" {
		return netip.PrefixFrom(addr, addr.BitLen()), true
	}
	return netip.Prefix{}, false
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
