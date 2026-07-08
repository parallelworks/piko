// Package settings loads and saves pw code agent settings at
// ~/.config/agents/settings.json, migrating the legacy `code` key out of the
// shared ~/.config/pw/settings.json on first access.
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
	"time"

	"github.com/parallelworks/core/internal/paths"
)

const (
	agentsDirName    = "agents"
	settingsFileName = "settings.json"
)

// CodeSettings holds configuration for the pw code agent.
type CodeSettings struct {
	Model               string                     `json:"model,omitempty"`
	Allocation          string                     `json:"allocation,omitempty"`
	PermissionMode      string                     `json:"permissionMode,omitempty"`
	AllowedTools        []string                   `json:"allowedTools,omitempty"`
	MaxTurnTokens       int64                      `json:"maxTurnTokens,omitempty"`
	CompactAt           int64                      `json:"compactAt,omitempty"`
	IncludeCoAuthoredBy *bool                      `json:"includeCoAuthoredBy,omitempty"`
	MCPServers          map[string]MCPServerConfig `json:"mcpServers,omitempty"`
	// AutoScroll keeps the full-screen transcript pinned to the bottom as output
	// streams. nil defaults to on.
	AutoScroll *bool `json:"autoScroll,omitempty"`
	// ReduceMotion disables the working-spinner animation. nil defaults to off.
	ReduceMotion *bool `json:"reduceMotion,omitempty"`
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

// ReduceMotionEnabled reports whether spinner animation should be suppressed. It
// defaults to false when unset.
func (c CodeSettings) ReduceMotionEnabled() bool {
	return c.ReduceMotion != nil && *c.ReduceMotion
}

// FilePath returns the global code-agent settings file, ~/.config/agents/settings.json.
// On first access (new file absent) it migrates the legacy `code` key out of the
// shared ~/.config/pw/settings.json.
func FilePath() (string, error) {
	newPath, err := paths.ConfigFileFor(agentsDirName, settingsFileName)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(newPath); os.IsNotExist(err) {
		migrateLegacyCode(newPath)
	}
	return newPath, nil
}

// migrateLegacyCode moves the `code` section from the shared pw settings file into
// the dedicated agents file (as top-level keys) and strips it from the pw file.
func migrateLegacyCode(newPath string) {
	oldPath, err := paths.ConfigFile(settingsFileName)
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
	if os.WriteFile(newPath, pretty.Bytes(), 0o644) != nil {
		return
	}
	delete(raw, "code")
	if rest, err := json.MarshalIndent(raw, "", "  "); err == nil {
		_ = os.WriteFile(oldPath, rest, 0o644)
	}
}

// LoadCode reads the global code settings; a missing or invalid file yields zero settings.
func LoadCode() CodeSettings {
	path, err := FilePath()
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
	return c
}

// modeledCodeKeys returns the JSON key names of CodeSettings fields.
func modeledCodeKeys() []string {
	t := reflect.TypeFor[CodeSettings]()
	keys := make([]string, 0, t.NumField())
	for f := range t.Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	return keys
}

// updateCode applies mutate to the persisted code settings (load, modify, save).
func updateCode(mutate func(*CodeSettings)) {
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
	// Drop modeled keys that are now empty (omitempty dropped them from the
	// overlay) so a cleared field — e.g. the last allow rule — doesn't linger.
	for _, key := range modeledCodeKeys() {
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

	// FilePath created the parent dir.
	return os.WriteFile(path, data, 0o644)
}

// SaveCodeModel persists the last-used model for pw code.
func SaveCodeModel(model string) {
	updateCode(func(c *CodeSettings) { c.Model = model })
}

// SaveCodeAllocation persists the last-used allocation for pw code.
func SaveCodeAllocation(allocation string) {
	updateCode(func(c *CodeSettings) { c.Allocation = allocation })
}

// SaveCodePermissionMode persists the last-chosen permission mode for pw code.
func SaveCodePermissionMode(mode string) {
	updateCode(func(c *CodeSettings) { c.PermissionMode = mode })
}

// SaveCodeAllowedTools persists the allowed tool rules for pw code.
func SaveCodeAllowedTools(tools []string) {
	updateCode(func(c *CodeSettings) { c.AllowedTools = tools })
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

// SaveCodeReduceMotion persists the reduce-motion (spinner animation) preference.
func SaveCodeReduceMotion(enabled bool) {
	updateCode(func(c *CodeSettings) { c.ReduceMotion = &enabled })
}
