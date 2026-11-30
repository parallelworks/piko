// Package settings loads and saves pw code agent settings at
// ~/.config/pw/code.json. These are Parallel Works preferences (allocation,
// pw-addressed model, TUI options), so they live under pw's own namespace;
// only the portable definitions in ~/.config/agents/{agents,commands} stay
// vendor-neutral. Older locations migrate on first access.
package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/parallelworks/core/internal/fsutil"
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
	DisableClaudeCode *bool  `json:"disableClaudeCode,omitempty"`
	ClaudeModel       string `json:"claudeModel,omitempty"`
	// Backend is the backend new sessions start on: "claude-code", or empty for native.
	Backend       string `json:"backend,omitempty"`
	ClaudeAccount string `json:"claudeAccount,omitempty"`
	Model         string `json:"model,omitempty"`
	Allocation    string `json:"allocation,omitempty"`
	// Effort is the reasoning effort sent with requests (e.g. low/medium/high);
	// empty leaves the provider default.
	Effort         string `json:"effort,omitempty"`
	PermissionMode string `json:"permissionMode,omitempty"`
	// UseAutoModeDuringPlan lets the auto reviewer answer plan mode's prompts, as Claude Code's setting of the same name does. User-level only; nil defaults to on.
	UseAutoModeDuringPlan *bool `json:"useAutoModeDuringPlan,omitempty"`
	// CodeReview is what /code-review reuses when an invocation leaves it out.
	CodeReview *CodeReviewSettings `json:"codeReview,omitempty"`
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
	// SubagentMaxTurns caps agentic steps in a delegated turn; unset = no cap.
	// A workspace file's 0 is ignored, so only a negative value removes a cap
	// the user file set.
	SubagentMaxTurns int `json:"subagentMaxTurns,omitempty"`
	// SubagentTimeoutMinutes is how long a delegated turn may go without progress;
	// 0 uses 15 minutes and a negative value disables the limit.
	SubagentTimeoutMinutes int `json:"subagentTimeoutMinutes,omitempty"`
	// PromptBackgroundWaitMinutes is how long a -p run following a goal waits on
	// background work after its last turn before stopping it; 0 uses 10 minutes
	// and a negative value waits however long the work runs.
	PromptBackgroundWaitMinutes int `json:"promptBackgroundWaitMinutes,omitempty"`
	// SubagentModel is the model delegated tasks run on when neither the agent
	// definition nor the Task call names one; empty = inherit the session's.
	SubagentModel string `json:"subagentModel,omitempty"`
	// Worktree configures the git worktrees pw code creates.
	Worktree *WorktreeSettings `json:"worktree,omitempty"`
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
	// Announcements are shown when pw code starts, one at random each launch.
	Announcements []string `json:"announcements,omitempty"`
	// Hooks holds raw per-event matcher groups; kept unparsed so the hooks
	// package owns validation without an import cycle.
	Hooks           map[string][]json.RawMessage `json:"hooks,omitempty"`
	DisableAllHooks *bool                        `json:"disableAllHooks,omitempty"`
	// AllowedEnvVars whitelists ${VAR} interpolation in http hook headers.
	AllowedEnvVars []string `json:"allowedEnvVars,omitempty"`
	// WebFetchAllowedPrivateNetworks are addresses and CIDR ranges WebFetch may reach though not public; only the user's own file sets them.
	WebFetchAllowedPrivateNetworks []string `json:"webFetchAllowedPrivateNetworks,omitempty"`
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
	// Sandbox runs the agent's shell commands under the operating system's sandbox; a workspace file may turn it on or
	// close loopback, never the reverse.
	Sandbox *SandboxSettings `json:"sandbox,omitempty"`
	// MouseClicks lets clicks act on the full-screen UI (select picker rows,
	// toggle blocks, drag-select); the wheel always scrolls. nil defaults to on.
	MouseClicks *bool `json:"mouseClicks,omitempty"`
	// AwaySummaryEnabled recaps the session while the terminal is out of focus. nil defaults to on.
	AwaySummaryEnabled *bool `json:"awaySummaryEnabled,omitempty"`
	// AutoUpdate lets the pw code daemon install the platform's newer pw over its own binary. nil defaults to on for
	// macOS and Windows, which laptops and desktops run, and off elsewhere, which includes every cluster.
	AutoUpdate *bool `json:"autoUpdate,omitempty"`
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
// It defaults to true when unset.
func (c CodeSettings) MouseClicksEnabled() bool {
	return c.MouseClicks == nil || *c.MouseClicks
}

// RecapEnabled reports whether the session is recapped while the user is away. It defaults to true when unset.
func (c CodeSettings) RecapEnabled() bool {
	return c.AwaySummaryEnabled == nil || *c.AwaySummaryEnabled
}

// AutoModeDuringPlan reports whether the auto reviewer answers plan mode's prompts. It defaults to true when unset.
func (c CodeSettings) AutoModeDuringPlan() bool {
	return c.UseAutoModeDuringPlan == nil || *c.UseAutoModeDuringPlan
}

// AutoUpdateEnabled reports whether the daemon may update pw itself; unset, it follows autoUpdateDefaultFor.
func (c CodeSettings) AutoUpdateEnabled() bool {
	if c.AutoUpdate == nil {
		return autoUpdateDefaultFor(runtime.GOOS)
	}
	return *c.AutoUpdate
}

func autoUpdateDefaultFor(goos string) bool {
	return goos == "darwin" || goos == "windows"
}

// ReduceMotionEnabled reports whether spinner animation should be suppressed. It
// defaults to false when unset.
func (c CodeSettings) ReduceMotionEnabled() bool {
	return c.ReduceMotion != nil && *c.ReduceMotion
}

// FilePath returns ~/.config/pw/code.json for a writer, creating its directory.
func FilePath() (string, error) {
	return paths.ConfigFile(codeSettingsFileName)
}

// lockSettings takes the cross-process pw settings lock and returns code.json's path.
func lockSettings() (path string, unlock func(), err error) {
	path, err = paths.ConfigFile(codeSettingsFileName)
	if err != nil {
		return "", nil, err
	}
	unlock, err = paths.AcquireFileLock(path)
	// An NFS home with no lock manager has no flock at all; saving unlocked beats never saving.
	if errors.Is(err, syscall.ENOLCK) || errors.Is(err, errors.ErrUnsupported) {
		return path, func() {}, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("lock the pw settings files: %w", err)
	}
	return path, unlock, nil
}

// lockCode holds codeMu and lockSettings, which a rewrite of code.json needs.
func lockCode() (path string, unlock func(), err error) {
	codeMu.Lock()
	path, unlockFile, err := lockSettings()
	if err != nil {
		codeMu.Unlock()
		return "", nil, err
	}
	return path, func() {
		unlockFile()
		codeMu.Unlock()
	}, nil
}

// lockWorkspaceSettings is lockCode for a workspace file, which stays writable where pw cannot create its config dir or lock file, as on a home over quota.
func lockWorkspaceSettings() (unlock func()) {
	codeMu.Lock()
	if _, unlockFile, err := lockSettings(); err == nil {
		return func() {
			unlockFile()
			codeMu.Unlock()
		}
	}
	return codeMu.Unlock
}

// lockSettingsWrite locks a raw settings edit, since workspace files have no lock of their own, and returns what an edit of code.json starts from.
func lockSettingsWrite(path string) (data []byte, isCode bool, unlock func(), err error) {
	codePath, err := ReadPath()
	if err != nil {
		return nil, false, func() {}, nil //nolint:nilerr // with no config dir resolved, path cannot be code.json and there is no lock to take
	}
	if filepath.Clean(path) != codePath {
		return nil, false, lockWorkspaceSettings(), nil
	}
	if codePath, unlock, err = lockCode(); err != nil {
		return nil, false, nil, err
	}
	if data, err = foldLegacyCode(codePath); err != nil {
		unlock()
		return nil, false, nil, err
	}
	return data, true, unlock, nil
}

// ReadPath resolves code.json without creating or migrating anything.
func ReadPath() (string, error) {
	return paths.ConfigPath(codeSettingsFileName)
}

// ReadSource names the files ReadCode reads.
func ReadSource() (CodeSource, error) {
	_, source, err := ReadCode()
	return source, err
}

// LoadCodeMCPServers returns the user's MCP servers with the files they come from, both from one read, and MCPServerErrors for any it skipped.
func LoadCodeMCPServers() (map[string]MCPServerConfig, CodeSource, error) {
	data, source, err := ReadCode()
	if source.File == "" {
		return nil, CodeSource{}, err
	}
	// Like LoadCode, a file pw cannot read or decode yields no servers; only skipped entries are reported.
	servers, err := ParseMCPServers(data)
	if _, skipped := errors.AsType[MCPServerErrors](err); !skipped {
		err = nil
	}
	return servers, source, err
}

// CodeSource names the files the code settings come from.
type CodeSource struct {
	// File is code.json, or the older file standing in for it while code.json does not exist.
	File   string
	legacy legacyCode
}

// Of names the file the setting at keys, such as ("mcpServers", name), comes from.
func (s CodeSource) Of(keys ...string) string {
	file, _ := s.olderFileOf(keys...)
	return file
}

// olderFileOf names the older file holding the setting at keys, File when none does.
func (s CodeSource) olderFileOf(keys ...string) (file string, found bool) {
	switch {
	case s.legacy.seedFrom != "" && hasKeys(s.legacy.seed, keys):
		return s.legacy.seedFrom, true
	case s.legacy.shared != "" && hasKeys(s.legacy.code, keys):
		return s.legacy.shared, true
	}
	return s.File, false
}

// AllowRulesFile names the file the allow rules come from, the pre-permissions allowedTools key included.
func (s CodeSource) AllowRulesFile() string {
	if file, ok := s.olderFileOf("permissions", "allow"); ok {
		return file
	}
	return s.Of("allowedTools")
}

func hasKeys(data []byte, keys []string) bool {
	for _, key := range keys {
		var object map[string]json.RawMessage
		if json.Unmarshal(data, &object) != nil {
			return false
		}
		var ok bool
		if data, ok = object[key]; !ok {
			return false
		}
	}
	return true
}

// betweenCodeReads runs between ReadCode's read of code.json and of the older files, for tests.
var betweenCodeReads func()

// ReadCode returns code.json, or what a fold would create it from, without writing.
func ReadCode() (data []byte, source CodeSource, err error) {
	path, err := ReadPath()
	if err != nil {
		return nil, CodeSource{}, err
	}
	data, err = readCodeFile(path)
	if !os.IsNotExist(err) {
		return data, CodeSource{File: path}, err
	}
	if betweenCodeReads != nil {
		betweenCodeReads()
	}
	legacy, legacyErr := readLegacyCode()
	// A fold that landed after the first read wrote code.json before its marker hid the shared key.
	data, err = readCodeFile(path)
	if !os.IsNotExist(err) || (legacyErr == nil && legacy.data == nil) {
		return data, CodeSource{File: path}, err
	}
	if legacyErr != nil {
		return nil, CodeSource{File: legacy.source}, legacyErr
	}
	return legacy.data, CodeSource{File: legacy.source, legacy: legacy}, nil
}

// readCodeFile reads code.json, taking an empty one for a missing one so it never shadows the older settings.
func readCodeFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err == nil && len(bytes.TrimSpace(data)) == 0 {
		return nil, &fs.PathError{Op: "read", Path: path, Err: fs.ErrNotExist}
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

// foldedMarkerFileName, beside code.json, stops pw reading the shared `code` key that older pw versions keep.
const foldedMarkerFileName = ".code-legacy-folded"

func foldedMarkerPath() (string, error) {
	return paths.ConfigPath(foldedMarkerFileName)
}

func legacyFolded() (bool, error) {
	path, err := foldedMarkerPath()
	if err != nil {
		return false, err
	}
	_, err = os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// markLegacyFoldedOnce writes the marker unless it is there already.
func markLegacyFoldedOnce() error {
	if folded, err := legacyFolded(); folded || err != nil {
		return err
	}
	path, err := foldedMarkerPath()
	if err != nil {
		return err
	}
	return writeFileAtomic(path, []byte("{}\n"), privateFilePerm)
}

// legacyCode is the agents dir's settings over the shared `code` key, which a missing code.json is created from.
type legacyCode struct {
	data     []byte
	source   string
	seed     []byte
	seedFrom string
	// code is the `code` key of shared.
	code   []byte
	shared string
}

func readLegacyCode() (legacyCode, error) {
	seed, seedFrom := agentsDirSettings()
	folded, err := legacyFolded()
	if err != nil {
		return legacyCode{}, err
	}
	var code []byte
	var sharedFrom string
	// FIXME(v7.130.0): remove the shared-key fold and its marker; anyone upgrading from v7.127.0 or earlier after that starts with default pw code settings.
	if !folded {
		code, sharedFrom = sharedPWCodeNow()
	}
	if code != nil {
		if _, err := decodeSettingsStrict(code); err != nil {
			return legacyCode{source: sharedFrom}, fmt.Errorf("the code settings in %s are not valid pw code settings, so pw will not move them; fix or remove them: %w", sharedFrom, err)
		}
	}
	switch {
	case seed == nil && code == nil:
		return legacyCode{}, nil
	case seed == nil:
		return legacyCode{data: code, source: sharedFrom, code: code, shared: sharedFrom}, nil
	case code == nil:
		return legacyCode{data: seed, source: seedFrom, seed: seed, seedFrom: seedFrom}, nil
	}
	var top, base map[string]json.RawMessage
	if err := json.Unmarshal(seed, &top); err != nil {
		return legacyCode{source: seedFrom}, err
	}
	if err := json.Unmarshal(code, &base); err != nil {
		return legacyCode{source: sharedFrom}, err
	}
	// A `"code": null` key unmarshals to a nil map.
	if base == nil {
		base = map[string]json.RawMessage{}
	}
	for key, value := range top {
		base[key] = layerEntries(value, base[key])
	}
	merged, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return legacyCode{source: seedFrom}, err
	}
	return legacyCode{data: merged, source: seedFrom, seed: seed, seedFrom: seedFrom, code: code, shared: sharedFrom}, nil
}

// layerEntries merges two objects entry by entry, so a fold keeps both files' MCP servers; anything else is over's.
func layerEntries(over, under json.RawMessage) json.RawMessage {
	var top, base map[string]json.RawMessage
	if json.Unmarshal(over, &top) != nil || top == nil || json.Unmarshal(under, &base) != nil || base == nil {
		return over
	}
	maps.Copy(base, top)
	merged, err := json.Marshal(base)
	if err != nil {
		return over
	}
	return merged
}

// foldLegacyCode returns what a locked write of code.json starts from.
func foldLegacyCode(path string) ([]byte, error) {
	if current, legacy, err := sharedPWSettingsPaths(); err == nil && legacy != "" {
		_, _ = paths.MigrateOnce(legacy, current)
	}
	data, err := readCodeFile(path)
	switch {
	case err == nil:
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			if json.Valid(data) {
				return nil, fmt.Errorf("%s must hold a JSON object, so pw will not save over it; fix or remove it", path)
			}
			return nil, fmt.Errorf("%s is not valid JSON, so pw will not save over it; fix or remove it: %w", path, err)
		}
		return data, nil
	case !os.IsNotExist(err):
		return nil, err
	}
	legacy, err := readLegacyCode()
	return legacy.data, err
}

// writeCode writes code.json, then the marker that hides what it was folded from.
func writeCode(path string, data []byte) error {
	if err := writeFileAtomic(path, data, privateFileMode(path)); err != nil {
		return err
	}
	return markLegacyFoldedOnce()
}

// agentsDirSettings reads the agents dir's settings, nil when the file is empty or another tool's.
func agentsDirSettings() (data []byte, path string) {
	path, err := paths.ConfigPathFor(agentsDirName, settingsFileName)
	if err != nil {
		return nil, ""
	}
	data, err = os.ReadFile(path)
	if err != nil {
		return nil, ""
	}
	decoded, err := DecodeSettings(data)
	if err != nil || decoded.Err != nil || (len(decoded.Skipped) == 0 && reflect.DeepEqual(decoded.Settings, CodeSettings{})) {
		return nil, ""
	}
	return data, path
}

// sharedPWSettingsPaths returns the shared pw settings file and its pre-XDG ~/pw location.
func sharedPWSettingsPaths() (current, legacy string, err error) {
	current, err = paths.ConfigPath(settingsFileName)
	if err != nil {
		return "", "", err
	}
	if home, herr := os.UserHomeDir(); herr == nil {
		legacy = filepath.Join(home, "pw", settingsFileName)
	}
	return current, legacy, nil
}

// sharedPWCode reads the `code` section of the first shared pw settings file that exists, and which file it was.
func sharedPWCode(candidates ...string) (code []byte, from string) {
	var data []byte
	err := os.ErrNotExist
	for _, from = range candidates {
		if from == "" {
			continue
		}
		if data, err = os.ReadFile(from); !os.IsNotExist(err) {
			break
		}
	}
	if err != nil {
		return nil, ""
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return nil, ""
	}
	codeRaw, ok := raw["code"]
	var object map[string]json.RawMessage
	// A key that is not an object would fail every fold, and so every save.
	if !ok || json.Unmarshal(codeRaw, &object) != nil {
		return nil, ""
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, codeRaw, "", "  ") != nil {
		return nil, ""
	}
	return pretty.Bytes(), from
}

// sharedPWCodeNow reads the shared pw settings file's `code` section wherever it is now.
func sharedPWCodeNow() (code []byte, from string) {
	current, legacy, err := sharedPWSettingsPaths()
	if err != nil {
		return nil, ""
	}
	// current again: a writer's move of the pre-XDG file can land between the first two reads.
	return sharedPWCode(current, legacy, current)
}

// LoadCode reads the global code settings; a missing or invalid file yields zero settings.
func LoadCode() CodeSettings {
	c, _ := loadCode()
	return c
}

// LoadCodeStrict is LoadCode reporting a file pw could not read or decode, for a
// setting whose default must not stand in for the user's own choice.
func LoadCodeStrict() (CodeSettings, error) { return loadCode() }

// loadCode is LoadCode reporting a file it could not read, which a save must not write over.
func loadCode() (CodeSettings, error) {
	data, source, err := ReadCode()
	if errors.Is(err, os.ErrNotExist) {
		return CodeSettings{}, nil
	}
	if err != nil {
		return CodeSettings{}, err
	}
	return decodeCode(data, source.File)
}

func decodeCode(data []byte, source string) (CodeSettings, error) {
	// saveCode leaves mcpServers as the file has it, so a malformed server neither hides the rest nor blocks a save.
	c, err := decodeSettingsStrict(data)
	if err != nil {
		return CodeSettings{}, fmt.Errorf("%s does not hold valid pw code settings, so pw will not save over it; fix or remove it: %w", source, err)
	}
	c.FoldLegacyAllowedTools()
	return c, nil
}

// decodeSettingsStrict is DecodeSettings failing on a setting that did not decode, though not on a skipped MCP server.
func decodeSettingsStrict(data []byte) (CodeSettings, error) {
	decoded, err := DecodeSettings(data)
	if err == nil {
		err = decoded.Err
	}
	return decoded.Settings, err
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

// updateCode applies mutate to the persisted code settings (load, modify, save), returning why a save failed.
func updateCode(mutate func(*CodeSettings)) error {
	return updateCodeIf(func(c *CodeSettings) bool {
		mutate(c)
		return true
	})
}

// updateCodeIf is updateCode for a mutate that reports whether it changed anything, saving nothing when it did not.
func updateCodeIf(mutate func(*CodeSettings) bool) error {
	path, unlock, err := lockCode()
	if err != nil {
		return err
	}
	defer unlock()
	data, err := foldLegacyCode(path)
	if err != nil {
		return err
	}
	c, err := decodeCode(data, path)
	if err != nil {
		return err
	}
	if !mutate(&c) {
		return nil
	}
	return saveCode(path, data, c)
}

// saveCode overlays only modeled keys on data, code.json's current content, so any unknown keys in the file survive.
func saveCode(path string, data []byte, c CodeSettings) error {
	raw := map[string]json.RawMessage{}
	_ = json.Unmarshal(data, &raw)
	// A file containing JSON `null` unmarshals the map to nil.
	if raw == nil {
		raw = map[string]json.RawMessage{}
	}
	if err := normalizeMCPServers(path, raw, data); err != nil {
		return err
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

	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}

	// Write-and-rename: subagent spawns read this file mid-session, and a
	// truncating in-place write would hand them a partial file that parses to
	// zero settings. lockSettings created the parent dir.
	return writeCode(path, out)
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

// A refused chmod is ignored: a network home can reject it, and the umask's narrower mode beats losing the settings.
func setFileMode(path string, perm os.FileMode) {
	if info, err := os.Stat(path); err == nil && info.Mode().Perm() != perm {
		_ = os.Chmod(path, perm)
	}
}

// The rename installs a new inode, so a symlink, FIFO or loose mode at path never covers the new content.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := fsutil.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".", perm)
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
func SaveCodeModel(model string) error {
	return updateCode(func(c *CodeSettings) { c.Model, c.Backend = model, "" })
}

// SaveCodeAllocation persists the last-used allocation for pw code.
func SaveCodeAllocation(allocation string) error {
	return updateCode(func(c *CodeSettings) { c.Allocation = allocation })
}

// SaveCodeEffort persists the last-chosen reasoning effort for pw code.
func SaveCodeEffort(effort string) error {
	return updateCode(func(c *CodeSettings) { c.Effort = effort })
}

// SandboxRequirements can only restrict execution, never replace approval.
type SandboxRequirements struct {
	Required          bool `json:"required,omitempty"`
	RequireFullForWeb bool `json:"requireFullForWeb,omitempty"`
}

// SandboxSettings run the agent's shell commands under the operating system's sandbox, as pw code sandbox does.
type SandboxSettings struct {
	SandboxRequirements
	// Enabled runs them sandboxed. When unset, the effective permission mode supplies the default.
	Enabled *bool `json:"enabled,omitempty"`
	// AllowLocalhost lets a sandboxed command on macOS reach loopback, the Mac's own, as a test's own server needs; it
	// reaches every service listening there too. Off by default, as in Codex and Claude Code; on Linux each command has a
	// loopback of its own whatever this says. nil = off.
	AllowLocalhost *bool `json:"allowLocalhost,omitempty"`
	// A workspace can require containment, but that choice can't confer approval.
	workspaceEnabled      bool
	workspaceRequirements SandboxRequirements
}

// WithWorkspace applies one trusted workspace layer without changing the user's sandbox preference.
func (s *SandboxSettings) WithWorkspace(layer *SandboxSettings) *SandboxSettings {
	if layer == nil {
		return s
	}
	var merged SandboxSettings
	if s != nil {
		merged = *s
	}
	merged.workspaceRequirements = merged.workspaceRequirements.with(layer.SandboxRequirements)
	merged.SandboxRequirements = merged.SandboxRequirements.with(layer.SandboxRequirements)
	if layer.Enabled != nil && *layer.Enabled {
		merged.workspaceEnabled = true
	}
	if layer.AllowLocalhost != nil && !*layer.AllowLocalhost {
		merged.AllowLocalhost = layer.AllowLocalhost
	}
	return &merged
}

func (r SandboxRequirements) with(other SandboxRequirements) SandboxRequirements {
	return SandboxRequirements{Required: r.Required || other.Required, RequireFullForWeb: r.RequireFullForWeb || other.RequireFullForWeb}
}

func (c *CodeSettings) TightenSandbox(r SandboxRequirements) {
	if r == (SandboxRequirements{}) {
		return
	}
	var merged SandboxSettings
	if c.Sandbox != nil {
		merged = *c.Sandbox
	}
	merged.SandboxRequirements = merged.SandboxRequirements.with(r)
	c.Sandbox = &merged
}

func (c CodeSettings) WorkspaceSandboxRequirements() SandboxRequirements {
	if c.Sandbox == nil {
		return SandboxRequirements{}
	}
	return c.Sandbox.workspaceRequirements
}

func (c CodeSettings) SandboxFullRequired(remote bool) bool {
	return c.Sandbox != nil && (c.Sandbox.Required || remote && c.Sandbox.RequireFullForWeb)
}

// SandboxEnabled includes containment required by a trusted workspace.
func (c CodeSettings) SandboxEnabled(defaultOn bool) bool {
	return (c.Sandbox != nil && c.Sandbox.workspaceEnabled) || c.SandboxAllowsApproval(defaultOn)
}

// SandboxAllowsApproval excludes workspace-only enablement when deciding if containment can stand in for approval.
func (c CodeSettings) SandboxAllowsApproval(defaultOn bool) bool {
	if c.Sandbox != nil && c.Sandbox.Enabled != nil {
		return *c.Sandbox.Enabled
	}
	return defaultOn
}

// SandboxLocalhost reports whether a sandboxed command on macOS reaches loopback. It defaults to false when unset.
func (c CodeSettings) SandboxLocalhost() bool {
	return c.Sandbox != nil && c.Sandbox.AllowLocalhost != nil && *c.Sandbox.AllowLocalhost
}

// WorktreeSettings configure the git worktrees pw code creates.
type WorktreeSettings struct {
	// BaseRef is what a new worktree branches from: "fresh", the default, for the remote's default branch, or
	// "head" for the current HEAD of where the session works.
	BaseRef string `json:"baseRef,omitempty"`
}

// Worktree base refs.
const (
	WorktreeBaseFresh = "fresh"
	WorktreeBaseHead  = "head"
)

// WorktreeBaseRef is the worktree.baseRef setting, "fresh" unless set to "head".
func (c CodeSettings) WorktreeBaseRef() string {
	if c.Worktree != nil && c.Worktree.BaseRef == WorktreeBaseHead {
		return WorktreeBaseHead
	}
	return WorktreeBaseFresh
}

// CodeReviewSettings are the last effort level and finding cap typed to /code-review.
type CodeReviewSettings struct {
	Level       string `json:"level,omitempty"`
	MaxFindings string `json:"maxFindings,omitempty"`
}

// SaveCodeReview applies update to the saved /code-review defaults under the
// settings lock, so one session's level never undoes another's cap, and writes
// nothing when they are unchanged.
func SaveCodeReview(update func(CodeReviewSettings) CodeReviewSettings) error {
	return updateCodeIf(func(c *CodeSettings) bool {
		current := CodeReviewSettings{}
		if c.CodeReview != nil {
			current = *c.CodeReview
		}
		review := update(current)
		if current == review {
			return false
		}
		if review == (CodeReviewSettings{}) {
			c.CodeReview = nil
		} else {
			c.CodeReview = &review
		}
		return true
	})
}

// SaveCodePermissionMode persists the last-chosen permission mode for pw code.
func SaveCodePermissionMode(mode string) error {
	return updateCode(func(c *CodeSettings) { c.PermissionMode = mode })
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
func SaveCodeRemoteNewSessions(enabled bool) error {
	return updateCode(func(c *CodeSettings) { c.remoteControl().NewSessions = &enabled })
}

// SaveCodeRemoteStart persists whether the web app may start sessions here.
func SaveCodeRemoteStart(enabled bool) error {
	return updateCode(func(c *CodeSettings) { c.remoteControl().Start = &enabled })
}

// SaveCodeRemoteMaxPermissionMode persists the remote permission ceiling.
func SaveCodeRemoteMaxPermissionMode(mode string) error {
	return updateCode(func(c *CodeSettings) { c.remoteControl().MaxPermissionMode = mode })
}

// SaveCodeRemoteControl applies edit to the remote control settings in one save.
func SaveCodeRemoteControl(edit func(*RemoteControlSettings)) error {
	return updateCode(func(c *CodeSettings) { edit(c.remoteControl()) })
}

// SaveCodeRemoteSelfConnect persists whether the daemon dials the platform itself.
func SaveCodeRemoteSelfConnect(enabled bool) error {
	return updateCode(func(c *CodeSettings) { c.remoteControl().SelfConnect = &enabled })
}

// SaveCodeDisableSubagents persists whether the Task tool is withheld.
func SaveCodeDisableSubagents(disabled bool) error {
	return updateCode(func(c *CodeSettings) { c.DisableSubagents = &disabled })
}

// SaveCodeSubagentModel persists the default model for delegated tasks.
func SaveCodeSubagentModel(model string) error {
	return updateCode(func(c *CodeSettings) { c.SubagentModel = model })
}

// SaveCodeSubagentConcurrency persists the concurrent-subagent bound.
func SaveCodeSubagentConcurrency(n int) error {
	return updateCode(func(c *CodeSettings) { c.SubagentConcurrency = n })
}

// SaveCodeSubagentDepth persists the Task nesting depth limit.
func SaveCodeSubagentDepth(n int) error {
	return updateCode(func(c *CodeSettings) { c.SubagentDepth = n })
}

// SaveCodeSessionRetentionDays persists the session retention window.
func SaveCodeSessionRetentionDays(n int) error {
	return updateCode(func(c *CodeSettings) { c.SessionRetentionDays = n })
}

// SaveCodeAutoCompactWindow persists the auto-compaction context window cap.
func SaveCodeAutoCompactWindow(n int64) error {
	return updateCode(func(c *CodeSettings) { c.AutoCompactWindow = n })
}

type PermissionSettings struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
	// AdditionalDirectories open to the file tools as --add-dir does; /add-dir's remember saves here.
	AdditionalDirectories []string `json:"additionalDirectories,omitempty"`
	// Ask is not enforced yet; raw so a copied block round-trips a save untouched.
	Ask json.RawMessage `json:"ask,omitempty"`
}

// UnenforcedPermissionKeys names permissions keys that are set but not read for decisions.
func (c CodeSettings) UnenforcedPermissionKeys() []string {
	if c.Permissions == nil || !rawListSet(c.Permissions.Ask) {
		return nil
	}
	return []string{"permissions.ask"}
}

func rawListSet(raw json.RawMessage) bool {
	var items []json.RawMessage
	return len(raw) > 0 && (json.Unmarshal(raw, &items) != nil || len(items) > 0)
}

// Rules returns the rules listed under permissions.<key>, allow or deny.
func (c CodeSettings) Rules(key string) []string {
	if c.Permissions == nil {
		return nil
	}
	return *c.Permissions.list(key)
}

// FoldLegacyAllowedTools moves the old allowedTools key into permissions.allow; the next save drops it.
func (c *CodeSettings) FoldLegacyAllowedTools() {
	if len(c.LegacyAllowedTools) == 0 {
		return
	}
	*c.rules("allow") = append(c.LegacyAllowedTools, c.Rules("allow")...)
	c.LegacyAllowedTools = nil
}

func (c *CodeSettings) rules(key string) *[]string {
	if c.Permissions == nil {
		c.Permissions = &PermissionSettings{}
	}
	return c.Permissions.list(key)
}

func (p *PermissionSettings) list(key string) *[]string {
	switch key {
	case "deny":
		return &p.Deny
	case AdditionalDirectoriesKey:
		return &p.AdditionalDirectories
	}
	return &p.Allow
}

// AdditionalDirectoriesKey names permissions.additionalDirectories for Rules and the rule savers.
const AdditionalDirectoriesKey = "additionalDirectories"

// UpdateCodeRules applies mutate to the saved rules under permissions.<key> with the settings lock held, saving only a change.
func UpdateCodeRules(key string, mutate func([]string) []string) error {
	return updateCodeList(func(c *CodeSettings) *[]string { return c.rules(key) }, mutate)
}

// SaveCodeIncludeCoAuthoredBy persists whether pw code appends its co-authored-by
// trailer to commits and pull requests.
func SaveCodeIncludeCoAuthoredBy(enabled bool) error {
	return updateCode(func(c *CodeSettings) { c.IncludeCoAuthoredBy = &enabled })
}

// SaveCodeAutoScroll persists the full-screen auto-scroll (follow) preference.
func SaveCodeAutoScroll(enabled bool) error {
	return updateCode(func(c *CodeSettings) { c.AutoScroll = &enabled })
}

// SaveCodeMouseClicks persists whether mouse clicks act on the full-screen UI.
func SaveCodeMouseClicks(enabled bool) error {
	return updateCode(func(c *CodeSettings) { c.MouseClicks = &enabled })
}

// SaveCodeRecap persists whether the session is recapped while the user is away.
func SaveCodeRecap(enabled bool) error {
	return updateCode(func(c *CodeSettings) { c.AwaySummaryEnabled = &enabled })
}

func SaveCodeAutoUpdate(enabled bool) error {
	return updateCode(func(c *CodeSettings) { c.AutoUpdate = &enabled })
}

func SaveCodeAgentsGrouping(grouping string) error {
	return updateCode(func(c *CodeSettings) { c.AgentsGrouping = grouping })
}

// SaveCodeReduceMotion persists the reduce-motion (spinner animation) preference.
func SaveCodeReduceMotion(enabled bool) error {
	return updateCode(func(c *CodeSettings) { c.ReduceMotion = &enabled })
}

// UpdateCodeTrustedSkills applies mutate to the saved project-skill trust decisions under the settings lock, saving only a change.
func UpdateCodeTrustedSkills(mutate func([]TrustedSkill) []TrustedSkill) error {
	return updateCodeList(func(c *CodeSettings) *[]TrustedSkill { return &c.TrustedSkills }, mutate)
}

// UpdateCodeDisabledSkills applies mutate to the saved per-skill opt-outs under the settings lock, saving only a change.
func UpdateCodeDisabledSkills(mutate func([]DisabledSkill) []DisabledSkill) error {
	return updateCodeList(func(c *CodeSettings) *[]DisabledSkill { return &c.DisabledSkills }, mutate)
}

func updateCodeList[T comparable](list func(*CodeSettings) *[]T, mutate func([]T) []T) error {
	return updateCodeIf(func(c *CodeSettings) bool {
		saved := list(c)
		updated := mutate(slices.Clone(*saved))
		if slices.Equal(*saved, updated) {
			return false
		}
		*saved = updated
		return true
	})
}

func SaveCodeClaudeAccount(account string) error {
	return updateCode(func(c *CodeSettings) { c.ClaudeAccount = account })
}

// ForgetCodeClaudeAccount returns new sessions to the default account when account was the preferred one.
func ForgetCodeClaudeAccount(account string) error {
	return updateCodeIf(func(c *CodeSettings) bool {
		if c.ClaudeAccount != account {
			return false
		}
		c.ClaudeAccount = ""
		return true
	})
}

// SaveCodeClaudeModel persists the last-used Claude model, and that new sessions start on Claude Code.
func SaveCodeClaudeModel(model string) error {
	return updateCode(func(c *CodeSettings) { c.ClaudeModel, c.Backend = model, "claude-code" })
}
