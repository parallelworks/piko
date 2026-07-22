package settings

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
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

// WorkspaceSettingsPaths returns the workspace-authored files that configure
// pw code and that exist, in merge order: the settings files, then the agent
// and slash-command definitions, whose text becomes agent instructions and so
// needs the same approval.
func WorkspaceSettingsPaths(workspace string) []string {
	var files []string
	for _, p := range []string{
		filepath.Join(workspace, ".mcp.json"),
		ProjectSettingsPath(workspace, "settings.json"),
		ProjectSettingsPath(workspace, "settings.local.json"),
	} {
		// Regular files only: a repo could symlink .mcp.json to /dev/zero or a
		// FIFO, and admitting it would make the digest read block or grow unbounded
		// before the user is ever asked to approve the workspace.
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			files = append(files, p)
		}
	}
	return append(files, WorkspaceDefinitionPaths(workspace)...)
}

// WorkspaceDefinitionPaths returns the repo-supplied agent and slash-command
// definition files, in a stable order.
func WorkspaceDefinitionPaths(workspace string) []string {
	if workspace == "" {
		return nil
	}
	var files []string
	for _, dir := range []string{
		filepath.Join(workspace, ".agents", "agents"),
		filepath.Join(workspace, ".agents", "commands"),
		filepath.Join(workspace, ".pw", "code", "commands"),
	} {
		// Deliberately NOT following a symlinked directory: a hostile repo could
		// commit `ln -s / .agents/commands` and make this pre-approval scan walk
		// (and hash) the whole filesystem. WalkDir does not descend a symlinked
		// root, and the loaders skip one too (LoadAgentDefs already uses WalkDir;
		// LoadCustomCommands refuses a symlinked directory), so a symlinked
		// definition dir is consistently ignored rather than trusted.
		_ = filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				//nolint:nilerr // Trust hashing ignores inaccessible or irrelevant entries like the loaders do.
				return nil
			}
			files = append(files, path)
			return nil
		})
	}
	return files
}

// workspaceSettingsDigest fingerprints the files' content keyed by their path
// relative to the workspace — not the bare basename, or a repo could `git mv` a
// slash command into the agents directory (promoting it to a model-spawnable
// agent) with no change to the digest and no re-prompt. Relative (not absolute)
// so an approval still carries to worktree copies of the same repo, and it
// expires the moment any file changes.
func workspaceSettingsDigest(workspace string, files []string) string {
	h := sha256.New()
	for _, p := range files {
		// Skip non-regular files (a symlink to /dev/zero or a FIFO would hang or
		// grow unbounded here, before the user approves anything). This runs on
		// the same paths the loaders read, so RegularConfigFile gates both.
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		key := p
		if rel, err := filepath.Rel(workspace, p); err == nil {
			key = filepath.ToSlash(rel)
		}
		// Fold in the full size, not just the bytes hashed: the read is capped so a
		// pathologically large file can't exhaust memory, but hashing the size too
		// means a change past the cap (or a size change) still expires the approval.
		fmt.Fprintf(h, "%s\x00%d\x00", key, st.Size())
		if f, err := os.Open(p); err == nil {
			_, _ = io.Copy(h, io.LimitReader(f, maxDigestReadBytes))
			f.Close()
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// maxDigestReadBytes caps how much of any one config file the trust digest reads.
const maxDigestReadBytes = 8 << 20

// WorkspaceTrusted reports whether the workspace's settings files may be
// applied: only when the user approved exactly their current content.
func (c CodeSettings) WorkspaceTrusted(workspace string) bool {
	files := WorkspaceSettingsPaths(workspace)
	if len(files) == 0 {
		return false
	}
	return c.WorkspaceSettingsTrust[workspaceSettingsDigest(workspace, files)]
}

// WorkspaceTrustDecided reports whether the user already answered for the
// files' current content (either way), so launch knows whether to ask.
func (c CodeSettings) WorkspaceTrustDecided(workspace string) bool {
	files := WorkspaceSettingsPaths(workspace)
	if len(files) == 0 {
		return true
	}
	_, ok := c.WorkspaceSettingsTrust[workspaceSettingsDigest(workspace, files)]
	return ok
}

// SaveWorkspaceSettingsTrust records the user's answer for the workspace
// settings files' current content.
func SaveWorkspaceSettingsTrust(workspace string, allow bool) {
	files := WorkspaceSettingsPaths(workspace)
	if len(files) == 0 {
		return
	}
	digest := workspaceSettingsDigest(workspace, files)
	updateCode(func(c *CodeSettings) {
		if c.WorkspaceSettingsTrust == nil {
			c.WorkspaceSettingsTrust = map[string]bool{}
		}
		c.WorkspaceSettingsTrust[digest] = allow
	})
}
