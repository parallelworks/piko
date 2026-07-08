package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/settings"
)

func TestBuildServerConfig(t *testing.T) {
	cases := []struct {
		name    string
		opts    addOptions
		want    settings.MCPServerConfig
		wantErr string
	}{
		{
			name: "stdio inferred from command",
			opts: addOptions{name: "s", command: "npx", args: []string{"-y", "tool"}, env: []string{"K=V", "X=a=b"}},
			want: settings.MCPServerConfig{Type: "stdio", Command: "npx", Args: []string{"-y", "tool"}, Env: map[string]string{"K": "V", "X": "a=b"}},
		},
		{
			name: "http inferred from url with headers and timeout",
			opts: addOptions{name: "s", url: "https://x.test/mcp", headers: []string{"Authorization: Bearer t"}, timeout: "60s"},
			want: settings.MCPServerConfig{Type: "http", URL: "https://x.test/mcp", Headers: map[string]string{"Authorization": "Bearer t"}, Timeout: settings.MCPDuration(60 * time.Second)},
		},
		{
			name: "streamable-http alias normalizes",
			opts: addOptions{name: "s", transport: "streamable-http", url: "https://x.test"},
			want: settings.MCPServerConfig{Type: "http", URL: "https://x.test"},
		},
		{
			name:    "sse requires url",
			opts:    addOptions{name: "s", transport: "sse"},
			wantErr: "requires a URL",
		},
		{
			name:    "command and url are mutually exclusive",
			opts:    addOptions{name: "s", command: "npx", url: "https://x.test"},
			wantErr: "not both",
		},
		{
			name:    "env rejected for http",
			opts:    addOptions{name: "s", url: "https://x.test", env: []string{"K=V"}},
			wantErr: "--env only applies",
		},
		{
			name:    "headers rejected for stdio",
			opts:    addOptions{name: "s", command: "npx", headers: []string{"K: V"}},
			wantErr: "--header only applies",
		},
		{
			name:    "double underscore name rejected",
			opts:    addOptions{name: "a__b", command: "npx"},
			wantErr: "tool namespacing",
		},
		{
			name:    "bad env syntax",
			opts:    addOptions{name: "s", command: "npx", env: []string{"NOVALUE"}},
			wantErr: "expected KEY=VALUE",
		},
		{
			name:    "bad transport",
			opts:    addOptions{name: "s", transport: "grpc", command: "npx"},
			wantErr: "invalid transport",
		},
		{
			name:    "bad timeout",
			opts:    addOptions{name: "s", command: "npx", timeout: "soon"},
			wantErr: "invalid timeout",
		},
		{
			name:    "url without scheme",
			opts:    addOptions{name: "s", transport: "http", url: "x.test/mcp"},
			wantErr: "http:// or https://",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name, cfg, err := buildServerConfig(tc.opts)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if name != tc.opts.name {
				t.Errorf("name: got %q", name)
			}
			if cfg.Type != tc.want.Type || cfg.Command != tc.want.Command || cfg.URL != tc.want.URL || cfg.Timeout != tc.want.Timeout {
				t.Errorf("config mismatch:\ngot  %+v\nwant %+v", cfg, tc.want)
			}
			for k, v := range tc.want.Env {
				if cfg.Env[k] != v {
					t.Errorf("env[%s]: got %q want %q", k, cfg.Env[k], v)
				}
			}
			for k, v := range tc.want.Headers {
				if cfg.Headers[k] != v {
					t.Errorf("headers[%s]: got %q want %q", k, cfg.Headers[k], v)
				}
			}
		})
	}
}

func TestMissingValues(t *testing.T) {
	cases := []struct {
		name string
		opts addOptions
		want []string // substrings, one per expected missing item; nil = complete
	}{
		{"complete stdio", addOptions{name: "s", command: "npx"}, nil},
		{"complete http", addOptions{name: "s", url: "https://x.test"}, nil},
		{"nothing given", addOptions{}, []string{"server name", "command"}},
		{"stdio without command", addOptions{name: "s", transport: "stdio"}, []string{"requires a command"}},
		{"http without url", addOptions{name: "s", transport: "http"}, []string{"requires a URL"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := missingValues(tc.opts)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d missing (%v), want %d", len(got), got, len(tc.want))
			}
			for i, w := range tc.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("missing[%d] = %q, want substring %q", i, got[i], w)
				}
			}
		})
	}
}

// TestAddCommandNonInteractive drives the cobra command end to end; under go
// test stdin/stdout are not TTYs, so the wizard never triggers.
func TestAddCommandNonInteractive(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	run := func(args ...string) error {
		return execMCP(nil, append([]string{"add"}, args...)...)
	}

	if err := run("-w", ws, "everything", "--", "npx", "-y", "tool"); err != nil {
		t.Fatalf("add failed: %v", err)
	}
	servers, err := settings.LoadMCPServersFrom(ws + "/.agents/settings.local.json")
	if err != nil || servers["everything"].Command != "npx" {
		t.Fatalf("server not written to local scope: %v %+v", err, servers)
	}

	// Same name again fails without --force, succeeds with it.
	if err := run("-w", ws, "everything", "--", "npx"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected already-exists error, got %v", err)
	}
	if err := run("-w", ws, "--force", "everything", "--", "node", "server.js"); err != nil {
		t.Fatalf("force overwrite failed: %v", err)
	}

	// Missing required values errors instead of hanging on a wizard.
	if err := run("-w", ws); err == nil || !strings.Contains(err.Error(), "missing required values") {
		t.Fatalf("expected missing-values error, got %v", err)
	}

	// Scope project writes .mcp.json.
	if err := run("-w", ws, "--transport", "http", "--scope", "project", "ctx", "https://x.test/mcp"); err != nil {
		t.Fatalf("project add failed: %v", err)
	}
	servers, _ = settings.LoadMCPServersFrom(ws + "/.mcp.json")
	if servers["ctx"].URL != "https://x.test/mcp" {
		t.Fatalf(".mcp.json not written: %+v", servers)
	}
}
