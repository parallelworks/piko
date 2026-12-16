package hooks

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var varRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_.]*)\}`)

// envRef additionally accepts the brace-less $VAR form expanded in http headers. Payload-path interpolation stays braces-only (varRef) so
// literal "$ARGUMENTS"-style text in mcp inputs is never rewritten.
var envRef = regexp.MustCompile(`\$(?:\{([A-Za-z_][A-Za-z0-9_]*)\}|([A-Za-z_][A-Za-z0-9_]*))`)

// expandEnv replaces ${VAR} and $VAR with environment values, but only for
// names on the user-level allowlist; a reference to any other name is an error
// so the literal never leaks to the network.
func expandEnv(s string, allowed []string, lookup func(string) (string, bool)) (string, error) {
	var badVar string
	out := envRef.ReplaceAllStringFunc(s, func(ref string) string {
		m := envRef.FindStringSubmatch(ref)
		name := m[1]
		if name == "" {
			name = m[2]
		}
		if !slices.Contains(allowed, name) {
			if badVar == "" {
				badVar = name
			}
			return ""
		}
		v, _ := lookup(name)
		return v
	})
	if badVar != "" {
		return "", fmt.Errorf("env var %q is not in allowedEnvVars", badVar)
	}
	return out, nil
}

// expandPayload replaces ${dotted.path} references with values from the hook
// payload (e.g. ${tool_input.command}); unresolvable paths become "".
func expandPayload(s string, payload []byte) string {
	var fields map[string]any
	if err := json.Unmarshal(payload, &fields); err != nil {
		return s
	}
	return varRef.ReplaceAllStringFunc(s, func(ref string) string {
		path := varRef.FindStringSubmatch(ref)[1]
		v, ok := lookupPath(fields, strings.Split(path, "."))
		if !ok {
			return ""
		}
		switch t := v.(type) {
		case string:
			return t
		default:
			b, err := json.Marshal(v)
			if err != nil {
				return ""
			}
			return string(b)
		}
	})
}

func lookupPath(m map[string]any, path []string) (any, bool) {
	var cur any = m
	for _, key := range path {
		obj, ok := cur.(map[string]any)
		if !ok {
			// tool_input arrives as raw JSON bytes; unwrap one level lazily.
			raw, isRaw := cur.(json.RawMessage)
			if !isRaw {
				return nil, false
			}
			var nested map[string]any
			if err := json.Unmarshal(raw, &nested); err != nil {
				return nil, false
			}
			obj = nested
		}
		cur, ok = obj[key]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// expandArguments substitutes $ARGUMENTS with the payload JSON, appending the
// payload when the placeholder is absent so the hook always sees its input.
func expandArguments(prompt string, payload []byte) string {
	if strings.Contains(prompt, "$ARGUMENTS") {
		return strings.ReplaceAll(prompt, "$ARGUMENTS", string(payload))
	}
	return prompt + "\n\nInput:\n" + string(payload)
}

// expandProjectDir resolves $PW_PROJECT_DIR / $CLAUDE_PROJECT_DIR in exec-form
// commands, which don't pass through a shell.
func expandProjectDir(s, workspace string) string {
	s = strings.ReplaceAll(s, "${PW_PROJECT_DIR}", workspace)
	s = strings.ReplaceAll(s, "$PW_PROJECT_DIR", workspace)
	s = strings.ReplaceAll(s, "${CLAUDE_PROJECT_DIR}", workspace)
	s = strings.ReplaceAll(s, "$CLAUDE_PROJECT_DIR", workspace)
	return s
}
