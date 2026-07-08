package settings

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// LoadMCPServersFrom reads just the mcpServers map from the settings file at
// path. A missing file yields (nil, nil).
func LoadMCPServersFrom(path string) (map[string]MCPServerConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var s CodeSettings
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	return s.MCPServers, nil
}

// UpsertMCPServerAt sets mcpServers[name] in the file at path, creating the
// file and parent directory as needed. Unknown top-level keys and sibling
// server entries are preserved byte-for-byte via a raw-JSON overlay.
func UpsertMCPServerAt(path, name string, cfg MCPServerConfig) error {
	raw, servers, err := readRawSettings(path)
	if err != nil {
		return err
	}
	entry, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	servers[name] = entry
	return writeRawSettings(path, raw, servers)
}

// RemoveMCPServerAt deletes mcpServers[name] from the file at path; removed is
// false when the name isn't defined there. An emptied mcpServers key is dropped.
func RemoveMCPServerAt(path, name string) (removed bool, err error) {
	raw, servers, err := readRawSettings(path)
	if err != nil {
		return false, err
	}
	if _, ok := servers[name]; !ok {
		return false, nil
	}
	delete(servers, name)
	return true, writeRawSettings(path, raw, servers)
}

func readRawSettings(path string) (raw, servers map[string]json.RawMessage, err error) {
	raw = map[string]json.RawMessage{}
	if data, rerr := os.ReadFile(path); rerr == nil {
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, nil, fmt.Errorf("parsing %s: %w", path, err)
		}
		// A file containing JSON `null` unmarshals the map to nil.
		if raw == nil {
			raw = map[string]json.RawMessage{}
		}
	} else if !os.IsNotExist(rerr) {
		return nil, nil, rerr
	}
	servers = map[string]json.RawMessage{}
	if existing, ok := raw["mcpServers"]; ok {
		if err := json.Unmarshal(existing, &servers); err != nil {
			return nil, nil, fmt.Errorf("parsing mcpServers in %s: %w", path, err)
		}
	}
	return raw, servers, nil
}

func writeRawSettings(path string, raw, servers map[string]json.RawMessage) error {
	if len(servers) == 0 {
		delete(raw, "mcpServers")
	} else {
		entry, err := json.Marshal(servers)
		if err != nil {
			return err
		}
		raw["mcpServers"] = entry
	}
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// projectDirCache memoizes the tree choice per workspace: callers stat once per
// process instead of per file, and the choice can't flip between calls.
var projectDirCache sync.Map // workspace -> config dir

// projectConfigDir picks one workspace config tree so reads and writes never
// split: .agents when it holds a settings file (or neither tree does), else legacy.
func projectConfigDir(workspace string) string {
	if dir, ok := projectDirCache.Load(workspace); ok {
		return dir.(string)
	}
	dir := resolveProjectConfigDir(workspace)
	projectDirCache.Store(workspace, dir)
	return dir
}

func resolveProjectConfigDir(workspace string) string {
	agents := filepath.Join(workspace, ".agents")
	legacy := filepath.Join(workspace, ".pw", "code")
	agentsFiles := treeSettingsFiles(agents)
	legacyFiles := treeSettingsFiles(legacy)
	if len(agentsFiles) == 0 && len(legacyFiles) > 0 {
		return legacy
	}
	if len(agentsFiles) > 0 && len(legacyFiles) > 0 {
		fmt.Fprintf(os.Stderr, "warning: ignoring legacy config %s; move it into %s to keep it\n",
			strings.Join(legacyFiles, ", "), agents)
	}
	return agents
}

func treeSettingsFiles(dir string) []string {
	var found []string
	for _, name := range []string{"settings.json", "settings.local.json"} {
		if p := filepath.Join(dir, name); fileExists(p) {
			found = append(found, p)
		}
	}
	return found
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// ProjectSettingsPath returns the workspace config file for name, in the tree
// chosen by projectConfigDir.
func ProjectSettingsPath(workspace, name string) string {
	return filepath.Join(projectConfigDir(workspace), name)
}

// ProjectSettingsWritePath returns where a workspace config file should be
// written — the same tree reads come from.
func ProjectSettingsWritePath(workspace, name string) string {
	return filepath.Join(projectConfigDir(workspace), name)
}
