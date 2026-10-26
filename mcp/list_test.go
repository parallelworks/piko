package mcp

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/settings"
)

// fixtureWorkspace writes servers at the user and project scopes; local scope
// is left empty so .mcp.json is the effective file.
func fixtureWorkspace(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	isolatedConfig(t, t.TempDir())
	global, err := settings.FilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.UpsertMCPServerAt(t.Context(), global, "globalsrv", settings.MCPServerConfig{Command: "gcmd"}); err != nil {
		t.Fatal(err)
	}
	if err := settings.UpsertMCPServerAt(t.Context(), filepath.Join(ws, ".mcp.json"), "projsrv", settings.MCPServerConfig{URL: "https://p.test/mcp", Type: "http"}); err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestCollectServers(t *testing.T) {
	ws := fixtureWorkspace(t)

	entries, err := collectServers(ws, "", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 servers, got %+v", entries)
	}
	byName := map[string]serverEntry{}
	for _, e := range entries {
		byName[e.Name] = e
	}
	if e := byName["globalsrv"]; e.Scope != scopeUser || e.Active {
		t.Errorf("globalsrv should be user-scope and shadowed: %+v", e)
	}
	if e := byName["projsrv"]; e.Scope != scopeProject || !e.Active {
		t.Errorf("projsrv should be project-scope and active: %+v", e)
	}

	// Scope filter narrows to one file; invalid scope errors.
	entries, err = collectServers(ws, scopeUser, io.Discard)
	if err != nil || len(entries) != 1 || entries[0].Name != "globalsrv" {
		t.Errorf("user filter: %+v, %v", entries, err)
	}
	if _, err := collectServers(ws, "bogus", io.Discard); err == nil {
		t.Error("invalid scope should error")
	}
}

// execMCP runs one invocation on a fresh command tree (cobra executes from the
// tree root, and pflag keeps parse state per tree).
func execMCP(out *bytes.Buffer, args ...string) error {
	if out == nil {
		out = &bytes.Buffer{}
	}
	cmd := NewCmd()
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs(args)
	return cmd.Execute()
}

func TestListCommandJSON(t *testing.T) {
	ws := fixtureWorkspace(t)

	var out bytes.Buffer
	if err := execMCP(&out, "list", "-w", ws, "-o", "json"); err != nil {
		t.Fatal(err)
	}
	var entries []serverEntry
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, out.String())
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
}

func TestGetCommand(t *testing.T) {
	ws := fixtureWorkspace(t)

	var out bytes.Buffer
	if err := execMCP(&out, "get", "-w", ws, "projsrv"); err != nil {
		t.Fatal(err)
	}
	var entry serverEntry
	if err := json.Unmarshal(out.Bytes(), &entry); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out.String())
	}
	if entry.Name != "projsrv" || !entry.Active || entry.Config.URL != "https://p.test/mcp" {
		t.Errorf("unexpected entry: %+v", entry)
	}

	if err := execMCP(nil, "get", "-w", ws, "nosuch"); err == nil || !strings.Contains(err.Error(), "no MCP server named") {
		t.Errorf("expected not-found error, got %v", err)
	}
}

func TestRemoveCommand(t *testing.T) {
	ws := fixtureWorkspace(t)
	// Define the same name at two scopes to exercise disambiguation.
	if err := settings.UpsertMCPServerAt(t.Context(), filepath.Join(ws, ".agents", "settings.json"), "projsrv", settings.MCPServerConfig{Command: "dup"}); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := execMCP(&out, append([]string{"remove"}, args...)...)
		return out.String(), err
	}

	// Ambiguous without --scope on a non-TTY.
	if _, err := run("-w", ws, "projsrv"); err == nil || !strings.Contains(err.Error(), "multiple files") {
		t.Fatalf("expected disambiguation error, got %v", err)
	}

	// --scope removes from exactly that file.
	out, err := run("-w", ws, "--scope", "agents", "projsrv")
	if err != nil || !strings.Contains(out, "Removed MCP server") {
		t.Fatalf("scoped remove failed: %v\n%s", err, out)
	}
	if servers, _ := settings.LoadMCPServersFrom(filepath.Join(ws, ".mcp.json")); servers["projsrv"].URL == "" {
		t.Error("wrong file modified: .mcp.json entry should survive")
	}

	// Now unambiguous.
	if _, err := run("-w", ws, "projsrv"); err != nil {
		t.Fatalf("unambiguous remove failed: %v", err)
	}
	if _, err := run("-w", ws, "projsrv"); err == nil {
		t.Error("removing a gone server should error")
	}
}

// Before code.json exists, each user server lists the older file it really comes from, and the listing heads each file once.
func TestCollectServersNamesTheFileEachUserServerComesFrom(t *testing.T) {
	config := t.TempDir()
	isolatedConfig(t, config)
	agents := filepath.Join(config, "agents", "settings.json")
	shared := filepath.Join(config, "pw", "settings.json")
	for path, contents := range map[string]string{
		agents: `{"mcpServers":{"a":{"command":"a"},"c":{"command":"c"}}}`,
		shared: `{"code":{"mcpServers":{"b":{"command":"b"}}}}`,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	ws := t.TempDir()
	entries, err := collectServers(ws, scopeUser, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, e := range entries {
		files[e.Name] = e.File
	}
	if files["a"] != agents || files["c"] != agents || files["b"] != shared {
		t.Errorf("files = %v, want a and c from %s and b from %s", files, agents, shared)
	}
	var out bytes.Buffer
	if err := execMCP(&out, "list", "-w", ws, "--scope", scopeUser); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{agents, shared} {
		if n := strings.Count(out.String(), file); n != 1 {
			t.Errorf("the listing names %s %d times, want once:\n%s", file, n, out.String())
		}
	}
}

// isolatedConfig points HOME at a fresh dir too, so a write never moves a real pre-XDG ~/pw/settings.json.
func isolatedConfig(t *testing.T, config string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", config)
}

// JSON, get and remove see servers by name; only the text listing groups a scope's servers by file.
func TestServersAreOrderedByNameOutsideTheTextListing(t *testing.T) {
	config := t.TempDir()
	isolatedConfig(t, config)
	for path, contents := range map[string]string{
		filepath.Join(config, "agents", "settings.json"): `{"mcpServers":{"a":{"command":"a"},"c":{"command":"c"}}}`,
		filepath.Join(config, "pw", "settings.json"):     `{"code":{"mcpServers":{"b":{"command":"b"}}}}`,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ws := t.TempDir()
	var out bytes.Buffer
	if err := execMCP(&out, "list", "-w", ws, "--scope", scopeUser, "-o", "json"); err != nil {
		t.Fatal(err)
	}
	var entries []serverEntry
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	if strings.Join(names, ",") != "a,b,c" {
		t.Errorf("JSON listing order = %v, want a, b, c", names)
	}
}
