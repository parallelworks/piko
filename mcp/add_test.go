package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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
	isolatedConfig(t, t.TempDir())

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

// A user server an older pw saved in the shared settings file blocks an add of the same name without --force, as one in code.json does.
func TestAddRefusesAUserServerStillInTheSharedSettings(t *testing.T) {
	config := t.TempDir()
	isolatedConfig(t, config)
	shared := filepath.Join(config, "pw", "settings.json")
	if err := os.MkdirAll(filepath.Dir(shared), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shared, []byte(`{"code":{"mcpServers":{"ctx":{"command":"old","env":{"K":"V"}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	err := execMCP(nil, "add", "-w", t.TempDir(), "--scope", "user", "ctx", "--", "new")
	if err == nil || !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), shared) {
		t.Fatalf("add over a server in the shared settings = %v, want an already-exists error naming %s", err, shared)
	}
	for _, name := range []string{"code.json", ".code-legacy-folded"} {
		if _, err := os.Stat(filepath.Join(config, "pw", name)); !os.IsNotExist(err) {
			t.Errorf("the refused add wrote %s (stat: %v)", name, err)
		}
	}
}

// A mistyped setting elsewhere in code.json does not hide a server of the same name from the add.
func TestAddRefusesAUserServerBesideAMistypedSetting(t *testing.T) {
	config := t.TempDir()
	isolatedConfig(t, config)
	code := filepath.Join(config, "pw", "code.json")
	if err := os.MkdirAll(filepath.Dir(code), 0o700); err != nil {
		t.Fatal(err)
	}
	const before = `{"subagentDepth":"3","mcpServers":{"ctx":{"command":"old","env":{"K":"V"}}}}`
	if err := os.WriteFile(code, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}

	err := execMCP(nil, "add", "-w", t.TempDir(), "--scope", "user", "ctx", "--", "new")
	if err == nil || !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), code) {
		t.Fatalf("add over a server in a code.json with a mistyped setting = %v, want an already-exists error naming %s", err, code)
	}
	if data, _ := os.ReadFile(code); string(data) != before {
		t.Errorf("the refused add rewrote code.json: %s", data)
	}
}

// A mistyped setting elsewhere in a workspace file neither hides a server of the same name from the add nor blocks adding another.
func TestAddReadsOnlyTheServersOfAWorkspaceFile(t *testing.T) {
	isolatedConfig(t, t.TempDir())
	ws := t.TempDir()
	local := settings.ProjectSettingsPath(ws, "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	const before = `{"subagentDepth":"3","mcpServers":{"ctx":{"command":"old"}}}`
	if err := os.WriteFile(local, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}

	err := execMCP(nil, "add", "-w", ws, "ctx", "--", "new")
	if err == nil || !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), local) {
		t.Fatalf("add over a server beside a mistyped setting = %v, want an already-exists error naming %s", err, local)
	}
	if data, _ := os.ReadFile(local); string(data) != before {
		t.Errorf("the refused add rewrote %s: %s", local, data)
	}
	if err := execMCP(nil, "add", "-w", ws, "other", "--", "o"); err != nil {
		t.Fatalf("add of a new server beside a mistyped setting = %v", err)
	}
}

// A mistyped setting elsewhere in the file does not hide an added server from list or remove.
func TestAddListRemoveBesideAMistypedSetting(t *testing.T) {
	for _, scope := range []string{scopeUser, scopeLocal} {
		t.Run(scope, func(t *testing.T) {
			config := t.TempDir()
			isolatedConfig(t, config)
			ws := t.TempDir()
			file := filepath.Join(config, "pw", "code.json")
			if scope == scopeLocal {
				file = settings.ProjectSettingsPath(ws, "settings.local.json")
			}
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(`{"subagentDepth":"3"}`), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := execMCP(nil, "add", "-w", ws, "--scope", scope, "ctx", "--", "npx"); err != nil {
				t.Fatalf("add = %v", err)
			}
			var out bytes.Buffer
			if err := execMCP(&out, "list", "-w", ws, "-o", "json"); err != nil {
				t.Fatal(err)
			}
			var entries []serverEntry
			if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
				t.Fatalf("invalid JSON output: %v\n%s", err, out.String())
			}
			if len(entries) != 1 || entries[0].Name != "ctx" || entries[0].Scope != scope || !entries[0].Active {
				t.Fatalf("list after add = %+v, want the active %s server ctx", entries, scope)
			}
			if err := execMCP(nil, "remove", "-w", ws, "ctx"); err != nil {
				t.Fatalf("remove = %v", err)
			}
			if servers, err := settings.LoadMCPServersFrom(file); err != nil || len(servers) != 0 {
				t.Errorf("servers after remove = %v, %v; want none", servers, err)
			}
		})
	}
}

// A malformed server is skipped with a warning naming it, and the file's other servers still list and remove.
func TestListAndRemoveBesideAMalformedServer(t *testing.T) {
	isolatedConfig(t, t.TempDir())
	ws := t.TempDir()
	local := settings.ProjectSettingsPath(ws, "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte(`{"mcpServers":{"good":{"command":"g"},"bad":{"args":"x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	cmd := NewCmd()
	var stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"list", "-w", ws, "-o", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var entries []serverEntry
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, out.String())
	}
	if len(entries) != 1 || entries[0].Name != "good" || !entries[0].Active {
		t.Fatalf("list = %+v, want only the active server good", entries)
	}
	if !strings.Contains(stderr.String(), `"bad"`) {
		t.Errorf("list warned %q, want a warning naming bad", stderr.String())
	}
	if err := execMCP(nil, "remove", "-w", ws, "good"); err != nil {
		t.Fatalf("remove good = %v", err)
	}
	if data, _ := os.ReadFile(local); strings.Contains(string(data), "good") || !strings.Contains(string(data), "bad") {
		t.Errorf("after remove the file holds %s, want only bad", data)
	}
	if err := execMCP(nil, "remove", "-w", ws, "bad"); err != nil {
		t.Fatalf("remove bad, the server the warning names = %v", err)
	}
	if data, _ := os.ReadFile(local); strings.Contains(string(data), "bad") {
		t.Errorf("after removing bad the file holds %s", data)
	}
}
