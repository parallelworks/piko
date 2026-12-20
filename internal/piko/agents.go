package piko

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/problems"
)

// adhocAgentSource is the Source of a definition --agents passed.
const adhocAgentSource = "--agents"

// ParseAgentDefsJSON parses ad-hoc agent definitions passed on the command
// line (--agents), keyed by name, mirroring the frontmatter fields.
func ParseAgentDefsJSON(s string) (map[string]agentdef.Def, error) {
	var raw map[string]struct {
		// Name is accepted (the frontmatter has it) but ignored — the map key is
		// the identity. Present so DisallowUnknownFields rejects only keys that
		// actually carry a restriction, not this harmless one.
		Name            string            `json:"name"`
		Description     string            `json:"description"`
		Tools           []string          `json:"tools"`
		DisallowedTools []string          `json:"disallowedTools"`
		Model           string            `json:"model"`
		PermissionMode  string            `json:"permissionMode"`
		Isolation       string            `json:"isolation"`
		MaxTurns        int               `json:"maxTurns"`
		TimeoutMinutes  int               `json:"timeoutMinutes"`
		Background      bool              `json:"background"`
		Color           string            `json:"color"`
		InitialPrompt   string            `json:"initialPrompt"`
		Skills          []string          `json:"skills"`
		MCPServers      []json.RawMessage `json:"mcpServers"`
		Prompt          string            `json:"prompt"`
	}
	// Reject unknown keys rather than silently dropping them: a mistyped or
	// hyphenated alias like "permission-mode" (which the markdown parser accepts)
	// would otherwise vanish, and a definition written to be restricted would run
	// at the session's full authority with no error.
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return nil, jsonProblem(problems.AgentInvalid, "--agents JSON", err)
	}
	defs := make(map[string]agentdef.Def, len(raw))
	for name, d := range raw {
		servers, err := parseAgentMCPServersJSON(d.MCPServers)
		if err != nil {
			return nil, err
		}
		defs[name] = agentdef.Def{
			Name: name, Description: d.Description, Tools: d.Tools,
			Disallowed: d.DisallowedTools, Model: d.Model,
			PermissionMode: d.PermissionMode, Isolation: d.Isolation,
			MaxTurns: d.MaxTurns, TimeoutMinutes: d.TimeoutMinutes,
			Background: d.Background, Color: d.Color,
			InitialPrompt: d.InitialPrompt, Skills: d.Skills, MCPServers: servers,
			Prompt: d.Prompt, Source: adhocAgentSource,
		}
	}
	return defs, nil
}

func parseAgentMCPServersJSON(entries []json.RawMessage) ([]agentdef.MCPServer, error) {
	out := make([]agentdef.MCPServer, 0, len(entries))
	for _, raw := range entries {
		var name string
		if err := json.Unmarshal(raw, &name); err == nil {
			out = append(out, agentdef.MCPServer{Name: name})
			continue
		}
		var inline map[string]json.RawMessage
		if err := json.Unmarshal(raw, &inline); err != nil || len(inline) != 1 {
			return nil, invalid(problems.AgentInvalid, "--agents JSON: mcpServers entry %s must be a server name or a single-key object", string(raw))
		}
		for name, cfgRaw := range inline {
			cfg, err := agentdef.DecodeMCPServerConfig(cfgRaw)
			if err != nil {
				return nil, jsonProblem(problems.AgentInvalid, fmt.Sprintf("--agents JSON: mcpServers server %q", name), err)
			}
			out = append(out, agentdef.MCPServer{Name: name, Config: cfg})
		}
	}
	return out, nil
}

// jsonProblem describes a JSON decode failure of what in words; the decoder's
// own message stays the cause.
func jsonProblem(t *problem.Type, what string, err error) error {
	cause := errors.Join(errInvalidRequest, err)
	var syntax *json.SyntaxError
	var mismatch *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return t.Newf("%s is not valid JSON (byte %d)", what, syntax.Offset).WithCause(cause)
	case errors.As(err, &mismatch):
		return t.Newf("%s field %q must be %s, not %s", what, mismatch.Field, mismatch.Type, mismatch.Value).WithCause(cause)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return t.Newf("%s is empty or cut off", what).WithCause(cause)
	}
	// encoding/json has no type for a field DisallowUnknownFields rejects.
	if field, ok := strings.CutPrefix(fmt.Sprint(err), "json: unknown field "); ok {
		return t.Newf("%s has unknown field %s", what, field).WithCause(cause)
	}
	return t.Newf("%s could not be decoded", what).WithCause(cause)
}
