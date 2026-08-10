package hooks

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/parallelworks/core/cmd/cli/cmd/code/textutil"
)

// Layer is one settings source's raw hooks config, low-to-high precedence.
type Layer struct {
	Source          string
	UserLevel       bool
	Hooks           map[string][]json.RawMessage
	DisableAllHooks *bool
	AllowedEnvVars  []string
}

// Config is the parsed, validated hooks configuration snapshot.
type Config struct {
	Disabled       bool
	AllowedEnvVars []string
	Events         map[Event][]MatcherGroup
}

// Warning is a non-fatal config problem; one broken hook never breaks the rest.
type Warning struct {
	Source  string
	Message string
}

func (w Warning) String() string { return w.Source + ": " + w.Message }

// MatcherGroup is one {matcher, hooks[]} entry from a settings file.
type MatcherGroup struct {
	Matcher string    `json:"matcher"`
	Hooks   []HookDef `json:"hooks"`

	Source string  `json:"-"`
	m      matcher `json:"-"`
}

// HookDef is one hook handler definition.
type HookDef struct {
	Type    string  `json:"type,omitempty"`    // "command" (default) | "http" | "mcp_tool" | "prompt" | "agent"
	Timeout float64 `json:"timeout,omitempty"` // seconds; 0 = event default
	Async   bool    `json:"async,omitempty"`   // command only: fire and forget

	// command
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"` // present = exec form (no shell)

	// http
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"` // values may use ${VAR} or $VAR
	// AllowedEnvVars extends the user-level allowlist for this hook's header
	// expansion; ignored on project-layer hooks.
	AllowedEnvVars []string `json:"allowedEnvVars,omitempty"`

	// mcp_tool
	Server string         `json:"server,omitempty"`
	Tool   string         `json:"tool,omitempty"`
	Input  map[string]any `json:"input,omitempty"` // string leaves may use ${payload.path}

	// prompt / agent
	Prompt string `json:"prompt,omitempty"` // $ARGUMENTS = payload JSON
	Model  string `json:"model,omitempty"`  // prompt only; empty = session model

	source    string
	userLevel bool   // defined in a user-level settings layer
	dedup     string // precomputed dedupKey (set at parse time)
}

func (d HookDef) kind() string {
	if d.Type == "" {
		return "command"
	}
	return d.Type
}

// Source reports which settings file defined this hook.
func (d HookDef) Source() string { return d.source }

// Display is a short human-readable identity for /hooks and error messages.
func (d HookDef) Display() string {
	switch d.kind() {
	case "command":
		return d.Command
	case "http":
		return d.URL
	case "mcp_tool":
		return fmt.Sprintf("mcp:%s/%s", d.Server, d.Tool)
	case "prompt", "agent":
		return d.kind() + ": " + truncateString(d.Prompt, 60)
	default:
		return d.kind()
	}
}

func (d HookDef) validate() error {
	switch d.kind() {
	case "command":
		if d.Command == "" {
			return errors.New(`command hook missing "command"`)
		}
	case "http":
		if d.URL == "" {
			return errors.New(`http hook missing "url"`)
		}
	case "mcp_tool":
		if d.Server == "" || d.Tool == "" {
			return errors.New(`mcp_tool hook requires "server" and "tool"`)
		}
	case "prompt", "agent":
		if d.Prompt == "" {
			return fmt.Errorf("%s hook missing \"prompt\"", d.kind())
		}
	default:
		return fmt.Errorf("unknown hook type %q", d.Type)
	}
	if d.Async && d.kind() != "command" {
		return errors.New(`"async" is only supported for command hooks`)
	}
	// Clamp so timeout*time.Second can never overflow into a negative deadline.
	if d.Timeout < 0 || d.Timeout > maxHookTimeoutSeconds {
		return fmt.Errorf(`"timeout" must be between 0 and %d seconds`, int(maxHookTimeoutSeconds))
	}
	return nil
}

const maxHookTimeoutSeconds = 86400

// dedupKey identifies functionally identical hooks so the same definition
// configured in multiple layers runs once per dispatch.
func (d HookDef) dedupKey() string {
	if d.dedup != "" {
		return d.dedup
	}
	c := d
	c.source = ""
	b, err := json.Marshal(c)
	if err != nil {
		return fmt.Sprintf("%#v", c)
	}
	return string(b)
}

func truncateString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return string(textutil.TruncateUTF8([]byte(s), n)) + "…"
}
