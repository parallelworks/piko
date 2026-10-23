// Package settings loads and saves pw code agent settings at
// ~/.config/pw/code.json. These are Parallel Works preferences (allocation,
// pw-addressed model, TUI options), so they live under pw's own namespace;
// only the portable definitions in ~/.config/agents/{agents,commands} stay
// vendor-neutral. Older locations migrate on first access.
package settings

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/internal/paths"
)

const (
	agentsDirName    = "agents"
	settingsFileName = "settings.json"
	// codeSettingsFileName is pw code's own settings, under pw's namespace.
	codeSettingsFileName = "code.json"
	// localSettingsFileName is the private workspace settings file.
	localSettingsFileName = "settings.local.json"
)

// privateFilePerm keeps settings files that can hold literal MCP credentials
// (env values, bearer headers) owner-only.
const privateFilePerm os.FileMode = 0o600

// CodeSettings holds configuration for the pw code agent.
type CodeSettings struct {
	Model      string `json:"model,omitempty"`
	Allocation string `json:"allocation,omitempty"`
	// Effort is the reasoning effort sent with requests (e.g. low/medium/high);
	// empty leaves the provider default.
	Effort         string `json:"effort,omitempty"`
	PermissionMode string `json:"permissionMode,omitempty"`
	// Permissions is the permissions block; only Allow is enforced.
	Permissions *PermissionSettings `json:"permissions,omitempty"`
	// LegacyAllowedTools is the pre-permissions key; user-file loads fold it into Permissions.Allow.
	LegacyAllowedTools []string `json:"allowedTools,omitempty"`
	// RemoteControl is what the web app may do on this machine. User-level
	// only, and set from /settings in pw code rather than by hand.
	RemoteControl *RemoteControlSettings `json:"remoteControl,omitempty"`
	MaxTurnTokens int64                  `json:"maxTurnTokens,omitempty"`
	// MaxTurns caps agentic steps in one of the main session's turns; 0 =
	// unlimited. Reaching it asks the model for a final summary rather than
	// ending the turn with an error.
	MaxTurns  int   `json:"maxTurns,omitempty"`
	CompactAt int64 `json:"compactAt,omitempty"`
	// AutoCompactWindow caps the context window auto-compaction sizes against;
	// 0 = the model's own window.
	AutoCompactWindow int64 `json:"autoCompactWindow,omitempty"`
	// SubagentDepth is the maximum Task nesting depth; 0/1 = subagents cannot
	// spawn their own subagents.
	SubagentDepth int `json:"subagentDepth,omitempty"`
	// DisableSubagents withholds the Task tool entirely. A pointer so a
	// workspace override can force it in either direction.
	DisableSubagents *bool `json:"disableSubagents,omitempty"`
	// SubagentConcurrency bounds how many subagent tasks run at once; 0 = default (10).
	SubagentConcurrency int `json:"subagentConcurrency,omitempty"`
	// SubagentMaxTurns is the default agentic-step cap for delegated turns; 0
	// uses 30 and a negative value disables the cap.
	SubagentMaxTurns int `json:"subagentMaxTurns,omitempty"`
	// SubagentTimeoutMinutes is how long a delegated turn may go without progress;
	// 0 uses 15 minutes and a negative value disables the limit.
	SubagentTimeoutMinutes int `json:"subagentTimeoutMinutes,omitempty"`
	// SubagentModel is the model delegated tasks run on when neither the agent
	// definition nor the Task call names one; empty = inherit the session's.
	SubagentModel string `json:"subagentModel,omitempty"`
	// SessionRetentionDays deletes session transcripts (and their subagent
	// transcripts) older than this on startup; 0 or negative = keep forever
	// (the default — the sweep is opt-in).
	SessionRetentionDays int                        `json:"sessionRetentionDays,omitempty"`
	IncludeCoAuthoredBy  *bool                      `json:"includeCoAuthoredBy,omitempty"`
	MCPServers           map[string]MCPServerConfig `json:"mcpServers,omitempty"`
	// AutoScroll keeps the full-screen transcript pinned to the bottom as output
	// streams. nil defaults to on.
	AutoScroll *bool `json:"autoScroll,omitempty"`
	// ReduceMotion disables the working-spinner animation. nil defaults to off.
	ReduceMotion *bool `json:"reduceMotion,omitempty"`
	// Hooks holds raw per-event matcher groups; kept unparsed so the hooks
	// package owns validation without an import cycle.
	Hooks           map[string][]json.RawMessage `json:"hooks,omitempty"`
	DisableAllHooks *bool                        `json:"disableAllHooks,omitempty"`
	// AllowedEnvVars whitelists ${VAR} interpolation in http hook headers.
	AllowedEnvVars []string `json:"allowedEnvVars,omitempty"`
	// TrustedSkills records user-approved project skills, bound to the complete
	// bundle hash so editing instructions or resources requires re-approval.
	// Project settings never merge this field, so a repository cannot trust
	// itself.
	TrustedSkills []TrustedSkill `json:"trustedSkills,omitempty"`
	// DisabledSkills records explicit user opt-outs. Project settings never
	// merge this field, so a repository cannot hide a user's capabilities.
	DisabledSkills []DisabledSkill `json:"disabledSkills,omitempty"`
	// DisableSkillShellExecution stops skills/commands from running shell
	// placeholders and from merging their allowed-tools grants; a workspace file
	// may turn it on but not off a global opt-out. nil = off.
	DisableSkillShellExecution *bool `json:"disableSkillShellExecution,omitempty"`
	// MouseClicks lets clicks act on the full-screen UI (select picker rows,
	// toggle blocks, drag-select); the wheel always scrolls. nil defaults to
	// off: keystrokes only.
	MouseClicks *bool `json:"mouseClicks,omitempty"`
	// AwaySummaryEnabled recaps the session while the terminal is out of focus. nil defaults to on.
	AwaySummaryEnabled *bool `json:"awaySummaryEnabled,omitempty"`
	// AgentsGrouping is how the agents list groups sessions: "project" (the
	// default), "status" or "model".
	AgentsGrouping string `json:"agentsGrouping,omitempty"`
	// AgentsKeymap rebinds the agents list's keys, action name to keys, and
	// "open_agents" adds keys that open it from the chat.
	AgentsKeymap map[string][]string `json:"agentsKeymap,omitempty"`
	// WorkspaceSettingsTrust records the user's answers to the workspace-
	// settings prompt, keyed by a digest of the files' content: a repo-shipped
	// settings file can set the permission mode and pre-approve tools, so
	// nothing from a workspace applies until the user approved exactly that
	// content. User-level only; deliberately absent from the workspace merge.
	WorkspaceSettingsTrust map[string]bool `json:"workspaceSettingsTrust,omitempty"`
}

// TrustedSkill is one user-approved project skill: its directory and the
// SHA-256 of the complete bundle the approval was given for.
type TrustedSkill struct {
	Directory string `json:"directory"`
	SHA256    string `json:"sha256"`
}

// DisabledSkill identifies one discovered winner by source, name, and
// canonical directory. It remains disabled across content edits, but a
// different source or path is a different capability.
type DisabledSkill struct {
	Name      string `json:"name"`
	Source    string `json:"source"`
	Directory string `json:"directory"`
}

// MCPServerConfig configures one MCP server pw code connects to. Type selects
// the transport ("stdio", "http", or "sse"); when empty it is inferred —
// stdio if Command is set, otherwise HTTP if URL is set.
type MCPServerConfig struct {
	Type    string            `json:"type,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	// Timeout is the connection timeout; 0 falls back to MCP_TIMEOUT, then a default.
	Timeout MCPDuration `json:"timeout,omitempty"`
}

// EffectiveType returns the canonical transport ("stdio", "http", or "sse"),
// normalizing aliases and inferring from Command/URL when Type is empty.
func (c MCPServerConfig) EffectiveType() string {
	switch t := strings.ToLower(strings.TrimSpace(c.Type)); t {
	case "stdio", "sse":
		return t
	case "http", "streamable-http", "streamable_http":
		return "http"
	case "":
		if c.Command != "" {
			return "stdio"
		}
		if c.URL != "" {
			return "http"
		}
		return ""
	default:
		return t
	}
}

// MCPDuration is an MCP timeout that accepts a bare number of milliseconds
// (matching the Claude config spec) or a duration string with a unit suffix
// such as "60s", "500ms", or "2m".
type MCPDuration time.Duration

func (d *MCPDuration) UnmarshalJSON(b []byte) error {
	s := string(b)
	if len(b) > 0 && b[0] == '"' {
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
	}
	// An unparsable or non-positive timeout means "unset"; erroring here would
	// make the callers (which swallow unmarshal errors) drop the whole file.
	if dur, ok := ParseMCPTimeout(s); ok {
		*d = MCPDuration(dur)
	} else {
		*d = 0
	}
	return nil
}

// MarshalJSON emits the timeout as integer milliseconds (Claude config spec).
// A sub-millisecond timeout rounds up to 1ms so a positive value never
// serializes as 0 ("unset").
func (d MCPDuration) MarshalJSON() ([]byte, error) {
	ms := time.Duration(d).Milliseconds()
	if ms == 0 && d > 0 {
		ms = 1
	}
	return json.Marshal(ms)
}

// ParseMCPTimeout parses an MCP timeout: a bare integer is milliseconds (Claude
// spec), otherwise a Go duration string with a unit suffix ("60s", "2m"). It
// returns false when s is empty or invalid.
func ParseMCPTimeout(s string) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	// JSON numbers are floats, so fractional milliseconds must parse too.
	if ms, err := strconv.ParseFloat(s, 64); err == nil {
		if math.IsNaN(ms) || ms <= 0 || ms > float64(math.MaxInt64/int64(time.Millisecond)) {
			return 0, false
		}
		return time.Duration(ms * float64(time.Millisecond)), true
	}
	if dur, err := time.ParseDuration(s); err == nil && dur > 0 {
		return dur, true
	}
	return 0, false
}

// AttributionEnabled reports whether pw code should append its attribution to
// commits and pull requests. It defaults to true when unset.
func (c CodeSettings) AttributionEnabled() bool {
	return c.IncludeCoAuthoredBy == nil || *c.IncludeCoAuthoredBy
}

// AutoScrollEnabled reports whether the full-screen transcript follows new
// output. It defaults to true when unset.
func (c CodeSettings) AutoScrollEnabled() bool {
	return c.AutoScroll == nil || *c.AutoScroll
}

// SubagentsDisabled reports whether the Task tool is withheld. nil defaults to enabled.
func (c CodeSettings) SubagentsDisabled() bool {
	return c.DisableSubagents != nil && *c.DisableSubagents
}

// MouseClicksEnabled reports whether mouse clicks act on the full-screen UI.
// It defaults to false when unset: the wheel scrolls, everything else is
// keyboard-driven.
func (c CodeSettings) MouseClicksEnabled() bool {
	return c.MouseClicks != nil && *c.MouseClicks
}

// RecapEnabled reports whether the session is recapped while the user is away. It defaults to true when unset.
func (c CodeSettings) RecapEnabled() bool {
	return c.AwaySummaryEnabled == nil || *c.AwaySummaryEnabled
}

// ReduceMotionEnabled reports whether spinner animation should be suppressed. It
// defaults to false when unset.
func (c CodeSettings) ReduceMotionEnabled() bool {
	return c.ReduceMotion != nil && *c.ReduceMotion
}

// FilePath returns the global code-agent settings file, ~/.config/pw/code.json,
// creating its directory for a writer and migrating from either older location
// on first access.
func FilePath() (string, error) {
	if _, err := paths.ConfigFile(codeSettingsFileName); err != nil {
		return "", err
	}
	return ReadPath()
}

// ReadPath is FilePath for readers: it creates a directory only to migrate settings into it.
func ReadPath() (string, error) {
	newPath, err := paths.ConfigPath(codeSettingsFileName)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(newPath); os.IsNotExist(err) {
		migrateLegacyCode(newPath)
	}
	return newPath, nil
}

// migrateLegacyCode seeds ~/.config/pw/code.json from whichever earlier
// location holds the settings: the vendor-neutral ~/.config/agents/settings.json
// they briefly lived in, else the `code` key of the shared ~/.config/pw/settings.json.
func migrateLegacyCode(newPath string) {
	if migrateFromAgentsDir(newPath) {
		return
	}
	migrateFromSharedPWSettings(newPath)
}

// migrateFromAgentsDir copies the settings out of the vendor-neutral agents
// dir. The agent and command definitions beside it are portable and stay put.
func migrateFromAgentsDir(newPath string) bool {
	base, err := paths.ConfigBase()
	if err != nil {
		return false
	}
	data, err := os.ReadFile(filepath.Join(base, agentsDirName, settingsFileName))
	if err != nil {
		return false
	}
	// The dir is a shared convention, so the file may be empty or belong to
	// another tool entirely. Adopting it regardless would report a successful
	// migration and permanently strand the real settings in the shared pw file.
	var parsed CodeSettings
	if json.Unmarshal(data, &parsed) != nil || reflect.DeepEqual(parsed, CodeSettings{}) {
		return false
	}
	if _, err := paths.ConfigFile(codeSettingsFileName); err != nil {
		return false
	}
	if writeFileAtomic(newPath, data, privateFileMode(newPath)) != nil {
		return false
	}
	// The old file is left in place: the dir is a shared convention, and
	// another tool adopting it may own this file on a machine where pw code
	// never ran. pw stops reading it once the new path exists.
	return true
}

// migrateFromSharedPWSettings lifts the `code` section out of the shared pw
// settings file into its own file, stripping it from the shared one.
func migrateFromSharedPWSettings(newPath string) {
	oldPath, err := paths.ConfigPath(settingsFileName)
	if err != nil {
		return
	}
	if home, herr := os.UserHomeDir(); herr == nil {
		_, _ = paths.MigrateOnce(filepath.Join(home, "pw", settingsFileName), oldPath)
	}
	data, err := os.ReadFile(oldPath)
	if err != nil {
		return
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return
	}
	codeRaw, ok := raw["code"]
	if !ok {
		return
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, codeRaw, "", "  ") != nil {
		return
	}
	if writeFileAtomic(newPath, pretty.Bytes(), privateFileMode(newPath)) != nil {
		return
	}
	delete(raw, "code")
	if rest, err := json.MarshalIndent(raw, "", "  "); err == nil {
		_ = writeFileAtomic(oldPath, rest, privateFileMode(oldPath))
	}
}

// LoadCode reads the global code settings; a missing or invalid file yields zero settings.
func LoadCode() CodeSettings {
	path, err := ReadPath()
	if err != nil {
		return CodeSettings{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return CodeSettings{}
	}
	var c CodeSettings
	if err := json.Unmarshal(data, &c); err != nil {
		return CodeSettings{}
	}
	c.FoldLegacyAllowedTools()
	return c
}

func modeledKeys(t reflect.Type) []string {
	keys := make([]string, 0, t.NumField())
	for f := range t.Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	return keys
}

// codeMu serializes read-modify-write cycles on the code settings file so two
// concurrent saves cannot drop each other's field.
var codeMu sync.Mutex

// updateCode applies mutate to the persisted code settings (load, modify, save).
func updateCode(mutate func(*CodeSettings)) {
	codeMu.Lock()
	defer codeMu.Unlock()
	c := LoadCode()
	mutate(&c)
	_ = saveCode(c)
}

// saveCode overlays only modeled keys so any unknown keys in the file survive.
func saveCode(c CodeSettings) error {
	path, err := FilePath()
	if err != nil {
		return err
	}

	raw := map[string]json.RawMessage{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &raw)
		// A file containing JSON `null` unmarshals the map to nil.
		if raw == nil {
			raw = map[string]json.RawMessage{}
		}
	}

	modeled, err := json.Marshal(c)
	if err != nil {
		return err
	}
	var modeledMap map[string]json.RawMessage
	if err := json.Unmarshal(modeled, &modeledMap); err != nil {
		return err
	}
	// mcpServers is edited per-file with byte-level preservation; round-tripping
	// it through the struct here would drop unknown keys and reformat timeouts.
	delete(modeledMap, "mcpServers")
	// A deny or defaultMode block copied from another tool must survive a save that only touched allow.
	mergePermissions(raw, modeledMap)
	// Drop modeled keys that are now empty (omitempty dropped them from the
	// overlay) so a cleared field — e.g. the last allow rule — doesn't linger.
	for _, key := range modeledKeys(reflect.TypeFor[CodeSettings]()) {
		if key == "mcpServers" {
			continue
		}
		if _, ok := modeledMap[key]; !ok {
			delete(raw, key)
		}
	}
	maps.Copy(raw, modeledMap)

	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}

	// Write-and-rename: subagent spawns read this file mid-session, and a
	// truncating in-place write would hand them a partial file that parses to
	// zero settings. FilePath created the parent dir.
	return writeFileAtomic(path, data, privateFileMode(path))
}

func mergePermissions(raw, modeled map[string]json.RawMessage) {
	var have, want map[string]json.RawMessage
	_ = json.Unmarshal(raw["permissions"], &have)
	_ = json.Unmarshal(modeled["permissions"], &want)
	if have == nil {
		have = map[string]json.RawMessage{}
	}
	for _, f := range modeledKeys(reflect.TypeFor[PermissionSettings]()) {
		delete(have, f)
	}
	maps.Copy(have, want)
	if len(have) == 0 {
		delete(modeled, "permissions")
		return
	}
	if merged, err := json.Marshal(have); err == nil {
		modeled["permissions"] = merged
	}
}

// privateFileMode is the mode to write a private settings file with: an
// existing mode survives only when it already grants nobody but the owner.
func privateFileMode(path string) os.FileMode {
	if info, err := os.Stat(path); err == nil && info.Mode().Perm()&^privateFilePerm == 0 {
		return info.Mode().Perm()
	}
	return privateFilePerm
}

// sharedFileMode is the mode to write a shared settings file with: an existing
// mode is preserved, and a new file matches the 0644 a plain write would get.
func sharedFileMode(path string) os.FileMode {
	if info, err := os.Stat(path); err == nil {
		return info.Mode().Perm()
	}
	return 0o644
}

// setFileMode applies perm to a freshly created file whose mode CreateTemp or
// the umask set differently. A failed chmod is ignored: network homes (NFS,
// SMB, some FUSE mounts) can reject it outright, and losing the settings there
// is worse than keeping the owner-only mode CreateTemp made.
func setFileMode(path string, perm os.FileMode) {
	if info, err := os.Stat(path); err == nil && info.Mode().Perm() != perm {
		_ = os.Chmod(path, perm)
	}
}

// writeFileAtomic replaces path with data at perm via a uniquely-named temp
// file in the same directory: codeMu only serializes one process, and a unique
// temp name lets concurrent pw code processes interleave writes and rename the
// result into place. The rename installs a new inode, so it never follows a
// symlink or FIFO sitting at path, and the data only ever exists in the
// owner-only temp file, so a loose mode already on path never covers the new
// content.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	setFileMode(name, perm)
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// SaveCodeModel persists the last-used model for pw code.
func SaveCodeModel(model string) {
	updateCode(func(c *CodeSettings) { c.Model = model })
}

// SaveCodeAllocation persists the last-used allocation for pw code.
func SaveCodeAllocation(allocation string) {
	updateCode(func(c *CodeSettings) { c.Allocation = allocation })
}

// SaveCodeEffort persists the last-chosen reasoning effort for pw code.
func SaveCodeEffort(effort string) {
	updateCode(func(c *CodeSettings) { c.Effort = effort })
}

// SaveCodePermissionMode persists the last-chosen permission mode for pw code.
func SaveCodePermissionMode(mode string) {
	updateCode(func(c *CodeSettings) { c.PermissionMode = mode })
}

// RemoteControlSettings is the owner's word on remote drive. nil fields keep
// the defaults: sessions are reachable only after /rc opens them, nothing
// starts from the web app, and the ceiling is accept-edits.
type RemoteControlSettings struct {
	// NewSessions starts new sessions with remote control on.
	NewSessions *bool `json:"newSessions,omitempty"`
	// Start lets the web app start sessions on this machine.
	Start *bool `json:"start,omitempty"`
	// MaxPermissionMode caps the permission mode a remote client may select.
	MaxPermissionMode string `json:"maxPermissionMode,omitempty"`
	// SelfConnect lets the pw code daemon dial the platform itself while
	// something here is open to remote drive. Off leaves the machine reachable
	// only through a pw agent.
	SelfConnect *bool `json:"selfConnect,omitempty"`
}

func (c *CodeSettings) remoteControl() *RemoteControlSettings {
	if c.RemoteControl == nil {
		c.RemoteControl = &RemoteControlSettings{}
	}
	return c.RemoteControl
}

// SaveCodeRemoteNewSessions persists whether new sessions start with remote control on.
func SaveCodeRemoteNewSessions(enabled bool) {
	updateCode(func(c *CodeSettings) { c.remoteControl().NewSessions = &enabled })
}

// SaveCodeRemoteStart persists whether the web app may start sessions here.
func SaveCodeRemoteStart(enabled bool) {
	updateCode(func(c *CodeSettings) { c.remoteControl().Start = &enabled })
}

// SaveCodeRemoteMaxPermissionMode persists the remote permission ceiling.
func SaveCodeRemoteMaxPermissionMode(mode string) {
	updateCode(func(c *CodeSettings) { c.remoteControl().MaxPermissionMode = mode })
}

// SaveCodeRemoteSelfConnect persists whether the daemon dials the platform itself.
func SaveCodeRemoteSelfConnect(enabled bool) {
	updateCode(func(c *CodeSettings) { c.remoteControl().SelfConnect = &enabled })
}

// SaveCodeDisableSubagents persists whether the Task tool is withheld.
func SaveCodeDisableSubagents(disabled bool) {
	updateCode(func(c *CodeSettings) { c.DisableSubagents = &disabled })
}

// SaveCodeSubagentModel persists the default model for delegated tasks.
func SaveCodeSubagentModel(model string) {
	updateCode(func(c *CodeSettings) { c.SubagentModel = model })
}

// SaveCodeSubagentConcurrency persists the concurrent-subagent bound.
func SaveCodeSubagentConcurrency(n int) {
	updateCode(func(c *CodeSettings) { c.SubagentConcurrency = n })
}

// SaveCodeSubagentDepth persists the Task nesting depth limit.
func SaveCodeSubagentDepth(n int) {
	updateCode(func(c *CodeSettings) { c.SubagentDepth = n })
}

// SaveCodeSessionRetentionDays persists the session retention window.
func SaveCodeSessionRetentionDays(n int) {
	updateCode(func(c *CodeSettings) { c.SessionRetentionDays = n })
}

// SaveCodeAutoCompactWindow persists the auto-compaction context window cap.
func SaveCodeAutoCompactWindow(n int64) {
	updateCode(func(c *CodeSettings) { c.AutoCompactWindow = n })
}

type PermissionSettings struct {
	Allow []string `json:"allow,omitempty"`
	// Deny and Ask are not enforced yet; raw so a copied block round-trips a save untouched.
	Deny json.RawMessage `json:"deny,omitempty"`
	Ask  json.RawMessage `json:"ask,omitempty"`
}

// UnenforcedPermissionKeys names permissions keys that are set but not read for decisions.
func (c CodeSettings) UnenforcedPermissionKeys() []string {
	if c.Permissions == nil {
		return nil
	}
	var keys []string
	if rawListSet(c.Permissions.Deny) {
		keys = append(keys, "permissions.deny")
	}
	if rawListSet(c.Permissions.Ask) {
		keys = append(keys, "permissions.ask")
	}
	return keys
}

func rawListSet(raw json.RawMessage) bool {
	var items []json.RawMessage
	return len(raw) > 0 && (json.Unmarshal(raw, &items) != nil || len(items) > 0)
}

func (c CodeSettings) AllowRules() []string {
	if c.Permissions == nil {
		return nil
	}
	return c.Permissions.Allow
}

// FoldLegacyAllowedTools moves the old allowedTools key into permissions.allow; the next save drops it.
func (c *CodeSettings) FoldLegacyAllowedTools() {
	if len(c.LegacyAllowedTools) == 0 {
		return
	}
	c.setAllowRules(append(c.LegacyAllowedTools, c.AllowRules()...))
	c.LegacyAllowedTools = nil
}

func (c *CodeSettings) setAllowRules(rules []string) {
	if c.Permissions == nil {
		c.Permissions = &PermissionSettings{}
	}
	c.Permissions.Allow = rules
}

func SaveCodeAllowRules(rules []string) {
	updateCode(func(c *CodeSettings) { c.setAllowRules(rules) })
}

// SaveCodeIncludeCoAuthoredBy persists whether pw code appends its co-authored-by
// trailer to commits and pull requests.
func SaveCodeIncludeCoAuthoredBy(enabled bool) {
	updateCode(func(c *CodeSettings) { c.IncludeCoAuthoredBy = &enabled })
}

// SaveCodeAutoScroll persists the full-screen auto-scroll (follow) preference.
func SaveCodeAutoScroll(enabled bool) {
	updateCode(func(c *CodeSettings) { c.AutoScroll = &enabled })
}

// SaveCodeMouseClicks persists whether mouse clicks act on the full-screen UI.
func SaveCodeMouseClicks(enabled bool) {
	updateCode(func(c *CodeSettings) { c.MouseClicks = &enabled })
}

// SaveCodeRecap persists whether the session is recapped while the user is away.
func SaveCodeRecap(enabled bool) {
	updateCode(func(c *CodeSettings) { c.AwaySummaryEnabled = &enabled })
}

func SaveCodeAgentsGrouping(grouping string) {
	updateCode(func(c *CodeSettings) { c.AgentsGrouping = grouping })
}

// SaveCodeReduceMotion persists the reduce-motion (spinner animation) preference.
func SaveCodeReduceMotion(enabled bool) {
	updateCode(func(c *CodeSettings) { c.ReduceMotion = &enabled })
}

// SaveCodeTrustedSkills persists project-skill trust decisions.
func SaveCodeTrustedSkills(skills []TrustedSkill) {
	updateCode(func(c *CodeSettings) { c.TrustedSkills = skills })
}

// SaveCodeDisabledSkills persists explicit per-skill opt-outs.
func SaveCodeDisabledSkills(skills []DisabledSkill) {
	updateCode(func(c *CodeSettings) { c.DisabledSkills = skills })
}
