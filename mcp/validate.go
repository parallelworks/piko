package mcp

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
)

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

// validateName rejects names that would break the mcp__<server>__<tool>
// namespacing of MCP tool names.
func validateName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("invalid server name %q: use letters, digits, hyphens, and underscores, starting with a letter or digit", name)
	}
	if strings.Contains(name, "__") {
		return fmt.Errorf("invalid server name %q: double underscores conflict with tool namespacing (mcp__<server>__<tool>)", name)
	}
	return nil
}

// normalizeTransport canonicalizes a transport spelling via EffectiveType so
// the CLI accepts exactly the aliases the loader does.
func normalizeTransport(s string) (string, error) {
	switch t := (settings.MCPServerConfig{Type: s}).EffectiveType(); t {
	case "", "stdio", "http", "sse":
		return t, nil
	default:
		return "", fmt.Errorf("invalid transport %q: expected stdio, http, or sse", s)
	}
}

// validateServer checks the combination rules shared by the flag path and the
// wizard: transport-specific required fields and mutually exclusive options.
func validateServer(name string, cfg settings.MCPServerConfig) error {
	if err := validateName(name); err != nil {
		return err
	}
	transport := cfg.EffectiveType()
	if transport == "" {
		transport = "http" // nothing set yet; fall into the URL-required error
	}
	if cfg.Command != "" && cfg.URL != "" {
		return errors.New("a server takes a command or a URL, not both")
	}
	switch transport {
	case "stdio":
		if cfg.Command == "" {
			return errors.New("stdio transport requires a command (pass it after \"--\")")
		}
		if cfg.URL != "" {
			return errors.New("stdio transport does not take a URL")
		}
		if len(cfg.Headers) > 0 {
			return errors.New("--header only applies to http/sse transports")
		}
	case "http", "sse":
		if cfg.URL == "" {
			return fmt.Errorf("%s transport requires a URL", transport)
		}
		if !strings.HasPrefix(cfg.URL, "http://") && !strings.HasPrefix(cfg.URL, "https://") {
			return fmt.Errorf("invalid URL %q: must start with http:// or https://", cfg.URL)
		}
		if cfg.Command != "" || len(cfg.Args) > 0 {
			return fmt.Errorf("%s transport does not take a command", transport)
		}
		if len(cfg.Env) > 0 {
			return errors.New("--env only applies to the stdio transport")
		}
	}
	return nil
}

// parseEnvVars converts repeatable KEY=VALUE flags into a map.
func parseEnvVars(raw []string) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(raw))
	for _, f := range raw {
		k, v, found := strings.Cut(f, "=")
		if !found || k == "" {
			return nil, fmt.Errorf("invalid env var %q: expected KEY=VALUE", f)
		}
		out[k] = v
	}
	return out, nil
}

// parseHeaderFlags converts repeatable "Key: Value" flags into a map.
func parseHeaderFlags(raw []string) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(raw))
	for _, h := range raw {
		k, v, found := strings.Cut(h, ":")
		if !found || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("invalid header %q: expected 'Key: Value'", h)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}
