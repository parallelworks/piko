package settings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
)

// ReadWorkspaceSettingsFile accepts exactly what workspaceSettingsDigest hashes as content, so the two must stay aligned.
func ReadWorkspaceSettingsFile(workspace, path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	// A symlinked config directory leaves the file itself regular; check the digest's boundary.
	resolved, err := resolveWithinWorkspace(workspace, path)
	if err != nil {
		return nil, err
	}
	resolvedInfo, err := os.Stat(resolved)
	if err != nil {
		return nil, err
	}
	if !resolvedInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", resolved)
	}
	if resolvedInfo.Size() > maxDigestReadBytes {
		return nil, fmt.Errorf("%s is larger than the %d bytes pw reads from a workspace settings file", path, maxDigestReadBytes)
	}
	// O_NONBLOCK so a FIFO swapped in after the stat cannot hang the read; SameFile rejects the swap.
	f, err := os.OpenFile(resolved, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(resolvedInfo, opened) {
		return nil, fmt.Errorf("%s changed while being read", path)
	}
	return io.ReadAll(io.LimitReader(f, maxDigestReadBytes))
}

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
	servers, err := ParseMCPServers(data)
	if err != nil {
		return servers, fmt.Errorf("parsing %s: %w", path, err)
	}
	return servers, nil
}

// MCPServerErrors names each mcpServers entry that failed to decode.
type MCPServerErrors map[string]error

func (e MCPServerErrors) Error() string {
	msgs := make([]string, 0, len(e))
	for _, name := range slices.Sorted(maps.Keys(e)) {
		msgs = append(msgs, fmt.Sprintf("MCP server %q is skipped: %v", name, e[name]))
	}
	return strings.Join(msgs, "; ")
}

// ParseMCPServers returns the servers in a settings file; with MCPServerErrors, the ones that decoded.
func ParseMCPServers(data []byte) (map[string]MCPServerConfig, error) {
	decoded, err := DecodeSettings(data)
	if err != nil {
		return nil, err
	}
	if len(decoded.Skipped) > 0 {
		return decoded.Settings.MCPServers, decoded.Skipped
	}
	return decoded.Settings.MCPServers, nil
}

// DecodedSettings is one settings file decoded.
type DecodedSettings struct {
	// Settings holds every setting that decoded; with Err set, only its MCP servers.
	Settings CodeSettings
	// Err is why the settings other than mcpServers did not decode.
	Err error
	// Skipped names each MCP server that did not decode.
	Skipped MCPServerErrors
}

// settingsFile shadows CodeSettings.MCPServers, which DecodeSettings decodes one server at a time.
type settingsFile struct {
	CodeSettings
	MCPServers rawServers `json:"mcpServers"`
}

// rawServers gathers every spelling of mcpServers in file order, as a plain decode into a map does: later names win, null clears.
type rawServers struct {
	entries map[string]json.RawMessage
	err     error
}

func (r *rawServers) UnmarshalJSON(data []byte) error {
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(data, &entries); err != nil {
		if r.err == nil {
			r.err = err
		}
		return nil
	}
	if entries == nil || r.entries == nil {
		r.entries = entries
		return nil
	}
	maps.Copy(r.entries, entries)
	return nil
}

// DecodeSettings decodes data once, each MCP server apart, failing only where no server is readable: data or its mcpServers is not an object.
func DecodeSettings(data []byte) (DecodedSettings, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return DecodedSettings{}, nil
	}
	var file settingsFile
	err := json.Unmarshal(data, &file)
	if _, invalid := errors.AsType[*json.SyntaxError](err); invalid || (err != nil && data[0] != '{') {
		return DecodedSettings{}, err
	}
	if file.MCPServers.err != nil {
		return DecodedSettings{}, fmt.Errorf("mcpServers: %w", file.MCPServers.err)
	}
	raw := file.MCPServers.entries
	decoded := DecodedSettings{Settings: file.CodeSettings, Err: err}
	if err != nil {
		decoded.Settings = CodeSettings{}
	}
	decoded.Settings.MCPServers = nil
	for name, entry := range raw {
		var cfg MCPServerConfig
		if err := json.Unmarshal(entry, &cfg); err != nil {
			if decoded.Skipped == nil {
				decoded.Skipped = MCPServerErrors{}
			}
			decoded.Skipped[name] = err
			continue
		}
		if decoded.Settings.MCPServers == nil {
			decoded.Settings.MCPServers = map[string]MCPServerConfig{}
		}
		decoded.Settings.MCPServers[name] = cfg
	}
	return decoded, nil
}

// ErrMCPServerExists is AddMCPServerAt's refusal of a server the file already defines.
var ErrMCPServerExists = errors.New("MCP server already exists")

// UpsertMCPServerAt sets mcpServers[name] in the file at path, creating the
// file and parent directory as needed. Unknown top-level keys and sibling
// server entries are preserved byte-for-byte via a raw-JSON overlay.
func UpsertMCPServerAt(ctx context.Context, path, name string, cfg MCPServerConfig) error {
	return putMCPServerAt(ctx, path, name, cfg, true)
}

// AddMCPServerAt is UpsertMCPServerAt returning ErrMCPServerExists rather than replacing a server, checked under the settings lock.
func AddMCPServerAt(ctx context.Context, path, name string, cfg MCPServerConfig) error {
	return putMCPServerAt(ctx, path, name, cfg, false)
}

func putMCPServerAt(ctx context.Context, path, name string, cfg MCPServerConfig, replace bool) error {
	entry, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return updateRawSettings(ctx, path, os.ReadFile, func(raw map[string]json.RawMessage) (bool, error) {
		key, servers, err := mcpServersMember(path, raw)
		if err != nil {
			return false, err
		}
		if _, ok := servers[name]; ok && !replace {
			return false, ErrMCPServerExists
		}
		if servers == nil {
			servers = map[string]json.RawMessage{}
		}
		servers[name] = entry
		return true, setRawKey(raw, key, servers)
	})
}

// RemoveMCPServerAt deletes mcpServers[name] from the file at path; removed is
// false when the name isn't defined there. An emptied mcpServers key is dropped.
func RemoveMCPServerAt(ctx context.Context, path, name string) (removed bool, err error) {
	err = updateRawSettings(ctx, path, os.ReadFile, func(raw map[string]json.RawMessage) (bool, error) {
		key, servers, err := mcpServersMember(path, raw)
		if err != nil {
			return false, err
		}
		if _, ok := servers[name]; !ok {
			return false, nil
		}
		delete(servers, name)
		removed = true
		if len(servers) == 0 {
			delete(raw, key)
			return true, nil
		}
		return true, setRawKey(raw, key, servers)
	})
	return removed, err
}

// mcpServersMember finds mcpServers under the one spelling normalizeMCPServers left, reusing it as reads match any case.
func mcpServersMember(path string, raw map[string]json.RawMessage) (string, map[string]json.RawMessage, error) {
	spellings := mcpServersSpellings(raw)
	if len(spellings) == 0 {
		return "mcpServers", nil, nil
	}
	for _, key := range spellings {
		var servers map[string]json.RawMessage
		if err := rawKey(path, raw, key, &servers); err != nil || len(spellings) == 1 {
			return key, servers, err
		}
	}
	return "", nil, fmt.Errorf("parsing mcpServers in %s: spelled %d ways", path, len(spellings))
}

func mcpServersSpellings(raw map[string]json.RawMessage) []string {
	var spellings []string
	for key := range raw {
		if strings.EqualFold(key, "mcpServers") {
			spellings = append(spellings, key)
		}
	}
	return spellings
}

// normalizeMCPServers merges every spelling of mcpServers, and every repeat of one, into one member as reads see them, since a rewrite sorts keys and keeps only a repeated key's last value.
// A spelling that is not an object changes nothing a decode sees, so it stays as written.
func normalizeMCPServers(path string, raw map[string]json.RawMessage, data []byte) error {
	spellings := mcpServersSpellings(raw)
	if len(spellings) == 0 {
		return nil
	}
	if key, ok := objectRepeatedAsNonObject(data); ok {
		return fmt.Errorf("%s has the key %q more than once, and its last value is not an object. Saving would lose the servers listed before it, so pw will not save over it; fix or remove the repeated key", path, key)
	}
	var file struct {
		MCPServers rawServers `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return err
	}
	slices.Sort(spellings)
	key := "mcpServers"
	var objects []string
	for _, spelling := range spellings {
		var servers map[string]json.RawMessage
		if json.Unmarshal(raw[spelling], &servers) != nil {
			if spelling == key {
				key = ""
			}
			continue
		}
		if len(spellings) == 1 && maps.EqualFunc(servers, file.MCPServers.entries, slices.Equal[json.RawMessage]) {
			return nil
		}
		objects = append(objects, spelling)
	}
	if len(objects) == 0 {
		return nil
	}
	if key == "" {
		key = objects[0]
	}
	for _, spelling := range objects {
		delete(raw, spelling)
	}
	if file.MCPServers.entries == nil {
		return nil
	}
	return setRawKey(raw, key, file.MCPServers.entries)
}

// objectRepeatedAsNonObject finds a top-level mcpServers key, in any case, that holds an object and then, repeated, a value that is neither an object nor null.
func objectRepeatedAsNonObject(data []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", false
	}
	heldObject := map[string]bool{}
	var lost []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return "", false
		}
		key, _ := tok.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return "", false
		}
		if !strings.EqualFold(key, "mcpServers") {
			continue
		}
		var servers map[string]json.RawMessage
		isObject := json.Unmarshal(value, &servers) == nil
		lost = slices.DeleteFunc(lost, func(k string) bool { return k == key })
		if !isObject && heldObject[key] {
			lost = append(lost, key)
		}
		heldObject[key] = heldObject[key] || (isObject && servers != nil)
	}
	if len(lost) == 0 {
		return "", false
	}
	return lost[0], true
}

func updateRulesAt(ctx context.Context, workspace, path, key string, mutate func(rules []string) []string) error {
	read := func(p string) ([]byte, error) { return ReadWorkspaceSettingsFile(workspace, p) }
	return updateRawSettings(ctx, path, read, func(raw map[string]json.RawMessage) (bool, error) {
		var perms map[string]json.RawMessage
		var rules []string
		if err := rawKey(path, raw, "permissions", &perms); err != nil {
			return false, err
		}
		if err := rawKey(path, perms, key, &rules); err != nil {
			return false, err
		}
		updated := mutate(slices.Clone(rules))
		if slices.Equal(rules, updated) {
			return false, nil
		}
		if perms == nil {
			perms = map[string]json.RawMessage{}
		}
		if len(updated) == 0 {
			delete(perms, key)
		} else if err := setRawKey(perms, key, updated); err != nil {
			return false, err
		}
		if len(perms) == 0 {
			delete(raw, "permissions")
			return true, nil
		}
		return true, setRawKey(raw, "permissions", perms)
	})
}

func rawKey(path string, raw map[string]json.RawMessage, key string, v any) error {
	if existing, ok := raw[key]; ok {
		if err := json.Unmarshal(existing, v); err != nil {
			return fmt.Errorf("parsing %s in %s: %w", key, path, err)
		}
	}
	return nil
}

func setRawKey(raw map[string]json.RawMessage, key string, v any) error {
	entry, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw[key] = entry
	return nil
}

// updateRawSettings writes only when mutate reports a change; keys mutate leaves alone survive byte for byte.
func updateRawSettings(ctx context.Context, path string, read func(string) ([]byte, error), mutate func(raw map[string]json.RawMessage) (bool, error)) error {
	if filepath.Base(path) == localSettingsFileName {
		defer keepLocalSettingsOutOfGit(ctx, path)
	}
	folded, isCode, unlock, err := lockSettingsWrite(path)
	if err != nil {
		return err
	}
	defer unlock()
	if isCode {
		read = func(string) ([]byte, error) { return folded, nil }
	}
	raw := map[string]json.RawMessage{}
	data, err := read(path)
	switch {
	case err == nil && len(bytes.TrimSpace(data)) > 0:
		if err := json.Unmarshal(data, &raw); err != nil {
			return fmt.Errorf("parsing %s: %w", path, err)
		}
		// A file containing JSON `null` unmarshals the map to nil.
		if raw == nil {
			raw = map[string]json.RawMessage{}
		}
		// A spelling that does not decode is left for the MCP writers to report.
		if err := normalizeMCPServers(path, raw, data); err != nil {
			return err
		}
	case err != nil && !os.IsNotExist(err):
		return err
	}
	changed, err := mutate(raw)
	if err != nil || !changed {
		return err
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if isCode {
		return writeCode(path, out)
	}
	if privateSettingsFile(path) {
		return writeFileAtomic(path, out, privateFileMode(path))
	}
	return writeFileAtomic(path, out, sharedFileMode(path))
}

// privateSettingsFile reports whether path is a settings file that can hold
// literal MCP credentials and is not meant to be shared: pw code's own user
// settings and the repository's local settings. The project .mcp.json and
// .agents/settings.json are source-controlled by design, so their modes are
// left alone. The parent directory is not narrowed either: the file mode is
// the protection, and .agents also holds the source-controlled tree that the
// rest of the host may need to read.
func privateSettingsFile(path string) bool {
	switch filepath.Base(path) {
	case codeSettingsFileName, localSettingsFileName:
		return true
	}
	return false
}

func ProjectSettingsPath(workspace, name string) string {
	if name == localSettingsFileName {
		return filepath.Join(localSettingsRoot(workspace), ".agents", name)
	}
	return filepath.Join(workspace, ".agents", name)
}

// A config directory symlinked past the trust boundary would aim pw code's own writes anywhere on the host.
func ProjectSettingsWritePath(workspace, name string) (string, error) {
	path := ProjectSettingsPath(workspace, name)
	if _, err := resolveWithinWorkspace(workspace, filepath.Dir(path)); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return path, nil
}

func resolveWithinWorkspace(workspace, path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if resolved, err = filepath.Abs(resolved); err != nil {
		return "", err
	}
	if boundary := settingsBoundary(workspace, path); !settingsPathWithin(boundary, resolved) {
		return "", fmt.Errorf("%s resolves to %s, outside %s", path, resolved, boundary)
	}
	return resolved, nil
}

// SaveWorkspaceRules edits permissions.<key> in a workspace settings file. Trust carries forward only when the user had approved the workspace or nothing was there to approve.
func SaveWorkspaceRules(ctx context.Context, workspace, name, key string, mutate func(rules []string) []string) error {
	path, err := ProjectSettingsWritePath(workspace, name)
	if err != nil {
		return err
	}
	files := WorkspaceSettingsPaths(workspace)
	trusted := len(files) == 0 || LoadCode().WorkspaceSettingsTrust[workspaceSettingsDigest(workspace, files)]
	if err := updateRulesAt(ctx, workspace, path, key, mutate); err != nil {
		return err
	}
	if trusted {
		return SaveWorkspaceSettingsTrust(workspace, true)
	}
	return nil
}

// WorkspaceSettingsPaths returns the workspace-authored files that configure
// pw code and that exist, in merge order: the settings files, then the agent,
// slash-command, and skill definitions whose text becomes agent instructions
// and so needs the same approval.
func WorkspaceSettingsPaths(workspace string) []string {
	var files []string
	for _, p := range []string{
		filepath.Join(workspace, ".mcp.json"),
		ProjectSettingsPath(workspace, "settings.json"),
		ProjectSettingsPath(workspace, localSettingsFileName),
	} {
		// Regular files only: a repo could symlink .mcp.json to /dev/zero or a
		// FIFO, and admitting it would make the digest read block or grow unbounded
		// before the user is ever asked to approve the workspace.
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
			files = append(files, p)
		}
	}
	return append(files, WorkspaceDefinitionPaths(workspace)...)
}

// WorkspaceDefinitionPaths returns the repo-supplied agent, slash-command, and
// skill definition files in a stable order.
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
	remainingSkillEntries := maxWorkspaceSkillDefinitionEntries
	for _, root := range WorkspaceSkillRoots(workspace) {
		if remainingSkillEntries == 0 {
			break
		}
		boundary := workspaceSkillBoundary(root)
		resolvedRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			if st, lstatErr := os.Lstat(root); lstatErr == nil && st.Mode()&os.ModeSymlink != 0 {
				files = append(files, root)
			}
			continue
		}
		resolvedRoot, err = filepath.Abs(resolvedRoot)
		if err != nil || !settingsPathWithin(boundary, resolvedRoot) {
			files = append(files, root)
			continue
		}
		rootLimit := min(maxWorkspaceSkillEntriesPerRoot, remainingSkillEntries)
		entries, overflow, err := readWorkspaceSkillDirBounded(resolvedRoot, rootLimit)
		if err != nil {
			continue
		}
		if overflow {
			remainingSkillEntries -= rootLimit
			files = append(files, root)
			continue
		}
		remainingSkillEntries -= len(entries)
		for _, entry := range entries {
			skillDir := filepath.Join(resolvedRoot, entry.Name())
			resolvedDir, err := filepath.EvalSymlinks(skillDir)
			if err != nil {
				if st, lstatErr := os.Lstat(skillDir); lstatErr == nil && st.Mode()&os.ModeSymlink != 0 {
					files = append(files, filepath.Join(root, entry.Name()))
				}
				continue
			}
			resolvedDir, err = filepath.Abs(resolvedDir)
			if err != nil || !settingsPathWithin(boundary, resolvedDir) {
				files = append(files, filepath.Join(root, entry.Name()))
				continue
			}
			path := filepath.Join(resolvedDir, "SKILL.md")
			resolvedFile, err := filepath.EvalSymlinks(path)
			if err != nil {
				if st, lstatErr := os.Lstat(path); lstatErr == nil && st.Mode()&os.ModeSymlink != 0 {
					files = append(files, filepath.Join(root, entry.Name(), "SKILL.md"))
				}
				continue
			}
			resolvedFile, err = filepath.Abs(resolvedFile)
			if err != nil || !settingsPathWithin(resolvedDir, resolvedFile) {
				files = append(files, filepath.Join(root, entry.Name(), "SKILL.md"))
				continue
			}
			if st, err := os.Stat(resolvedFile); err == nil && st.Mode().IsRegular() {
				files = append(files, filepath.Join(root, entry.Name(), "SKILL.md"))
			}
		}
	}
	return files
}

const (
	maxWorkspaceSkillDefinitionEntries = 2048
	maxWorkspaceSkillEntriesPerRoot    = 1024
	workspaceSkillReadDirBatch         = 128
)

func readWorkspaceSkillDirBounded(dir string, limit int) ([]os.DirEntry, bool, error) {
	if limit <= 0 {
		return nil, true, nil
	}
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.IsDir() {
		return nil, false, errors.New("not a directory")
	}

	entries := make([]os.DirEntry, 0, min(limit, workspaceSkillReadDirBatch))
	for len(entries) <= limit {
		want := min(workspaceSkillReadDirBatch, limit+1-len(entries))
		batch, readErr := f.ReadDir(want)
		entries = append(entries, batch...)
		if len(entries) > limit {
			return nil, true, nil
		}
		if readErr == io.EOF {
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
			return entries, false, nil
		}
		if readErr != nil {
			return nil, false, readErr
		}
		if len(batch) == 0 {
			return nil, false, errors.New("read directory returned no entries without EOF")
		}
	}
	return nil, true, nil
}

func workspaceSkillBoundary(root string) string {
	return canonicalDir(filepath.Dir(filepath.Dir(root)))
}

func settingsPathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// WorkspaceSkillRoots is the skills directory of the workspace and of each ancestor through the nearest git root, nearest first.
func WorkspaceSkillRoots(workspace string) []string {
	skillsOf := func(dir string) string {
		return filepath.Join(dir, ".agents", "skills")
	}
	roots := []string{skillsOf(workspace)}
	for dir := workspace; ; {
		// A worktree or submodule .git is a file, not a directory; Stat matches both.
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return roots
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return roots[:1]
		}
		dir = parent
		roots = append(roots, skillsOf(dir))
	}
}

// workspaceSettingsDigest fingerprints the files' content keyed by their path
// relative to the workspace — not the bare basename, or a repo could `git mv` a
// slash command into the agents directory (promoting it to a model-spawnable
// agent) with no change to the digest and no re-prompt. Relative (not absolute)
// so an approval still carries to worktree copies of the same repo, and it
// expires the moment any file changes.
func workspaceSettingsDigest(workspace string, files []string) string {
	h := sha256.New()
	trustBoundary := workspaceTrustBoundary(workspace)
	local := ProjectSettingsPath(workspace, localSettingsFileName)
	localBoundary := localSettingsBoundary(local)
	for _, p := range files {
		boundary := trustBoundary
		if p == local {
			boundary = localBoundary
		}
		st, err := os.Lstat(p)
		if err != nil {
			continue
		}
		key := p
		if p == local {
			key = ".agents/" + localSettingsFileName
		} else if rel, err := filepath.Rel(workspace, p); err == nil {
			key = filepath.ToSlash(rel)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(p)
			fmt.Fprintf(h, "%s\x00symlink\x00%s\x00", key, target)
			continue
		}
		if !st.Mode().IsRegular() {
			fmt.Fprintf(h, "%s\x00mode\x00%d\x00", key, st.Mode())
			continue
		}
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			fmt.Fprintf(h, "%s\x00unresolved\x00", key)
			continue
		}
		resolved, err = filepath.Abs(resolved)
		if err != nil || !settingsPathWithin(boundary, resolved) {
			fmt.Fprintf(h, "%s\x00outside-boundary\x00", key)
			continue
		}
		resolvedInfo, err := os.Stat(resolved)
		if err != nil || !resolvedInfo.Mode().IsRegular() {
			fmt.Fprintf(h, "%s\x00not-regular\x00", key)
			continue
		}
		// Fold in the full size, not just the bytes hashed: the read is capped so a
		// pathologically large file can't exhaust memory, but hashing the size too
		// means a change past the cap (or a size change) still expires the approval.
		readLimit := int64(maxDigestReadBytes)
		if isWorkspaceSkillDefinition(p) {
			if resolvedInfo.Size() > maxWorkspaceSkillFileBytes {
				fmt.Fprintf(h, "%s\x00%d\x00oversized-skill\x00", key, resolvedInfo.Size())
				continue
			}
			readLimit = maxWorkspaceSkillFileBytes
		}
		fmt.Fprintf(h, "%s\x00%d\x00", key, resolvedInfo.Size())
		if f, err := os.OpenFile(resolved, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			openedInfo, statErr := f.Stat()
			if statErr == nil && openedInfo.Mode().IsRegular() && os.SameFile(resolvedInfo, openedInfo) {
				_, _ = io.Copy(h, io.LimitReader(f, readLimit))
			} else {
				fmt.Fprintf(h, "changed-before-read\x00")
			}
			f.Close()
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func workspaceTrustBoundary(workspace string) string {
	roots := WorkspaceSkillRoots(workspace)
	if len(roots) == 0 {
		return workspace
	}
	return workspaceSkillBoundary(roots[len(roots)-1])
}

func isWorkspaceSkillDefinition(path string) bool {
	path = filepath.ToSlash(filepath.Clean(path))
	return filepath.Base(path) == "SKILL.md" && strings.Contains(path, "/.agents/skills/")
}

// maxDigestReadBytes caps how much of any one config file the trust digest reads.
const maxDigestReadBytes = 8 << 20

// Keep this aligned with pw code's SKILL.md loader. Together with the bounded
// definition count, it caps pre-approval skill reads at 128 MiB.
const maxWorkspaceSkillFileBytes int64 = 64 << 10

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
func SaveWorkspaceSettingsTrust(workspace string, allow bool) error {
	files := WorkspaceSettingsPaths(workspace)
	if len(files) == 0 {
		return nil
	}
	digest := workspaceSettingsDigest(workspace, files)
	return updateCode(func(c *CodeSettings) {
		if c.WorkspaceSettingsTrust == nil {
			c.WorkspaceSettingsTrust = map[string]bool{}
		}
		c.WorkspaceSettingsTrust[digest] = allow
	})
}
