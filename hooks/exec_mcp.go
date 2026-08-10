package hooks

import (
	"context"
	"encoding/json"
	"errors"
)

// runMCPTool calls an MCP tool with the hook's input template, interpolating
// ${payload.path} references.
func runMCPTool(ctx context.Context, deps Deps, def HookDef, payload []byte) execResult {
	if deps.MCP == nil {
		return execResult{err: errors.New("mcp_tool hook skipped: no MCP caller available in this session")}
	}
	args, err := json.Marshal(interpolateValue(def.Input, payload))
	if err != nil {
		return execResult{err: err}
	}
	text, err := deps.MCP.CallTool(ctx, def.Server, def.Tool, args)
	if err != nil {
		return execResult{err: err}
	}
	return execResult{stdout: []byte(text)}
}

// interpolateValue deep-walks the input template, expanding string leaves.
func interpolateValue(v any, payload []byte) any {
	switch t := v.(type) {
	case string:
		return expandPayload(t, payload)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[k] = interpolateValue(item, payload)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = interpolateValue(item, payload)
		}
		return out
	default:
		return v
	}
}
