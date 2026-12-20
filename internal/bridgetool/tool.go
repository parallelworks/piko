// Package bridgetool serves piko's tools to an agent that runs in another process, over MCP on loopback.
package bridgetool

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
	// Deferred lets PW join concurrent work at the mandatory batch boundary.
	Deferred bool
	// ReadOnly marks the tool readOnlyHint, which is what lets an agent run its calls alongside other read-only calls.
	ReadOnly bool
	Execute  func(context.Context, Request) (Result, error)
}

type Image struct {
	Data []byte
	MIME string
}

type Result struct {
	Text      string
	Images    []Image
	IsError   bool
	EndTurn   bool
	EndReason string
}

type Request struct {
	Name         string          `json:"tool_name"`
	Input        json.RawMessage `json:"input"`
	ID           string          `json:"tool_use_id"`
	RuntimeInput json.RawMessage `json:"-"`
}

const aliasPrefix = "pw_alias_"

// WireName is name as an agent calls it, after prefix and within limit characters: stable across catalog changes so imported history keeps its tool identities, and an alias for a name the agent can't take.
func WireName(prefix, name string, limit int, reserved ...string) string {
	valid := name != "" && len(prefix)+len(name) <= limit && !slices.Contains(reserved, name) && !strings.HasPrefix(name, aliasPrefix)
	// An alias ends in "_" and 32 hex digits.
	stemLimit := min(64, limit-len(prefix)-len(aliasPrefix)-33)
	var stem strings.Builder
	for _, ch := range name {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-' {
			if stem.Len() < stemLimit {
				stem.WriteRune(ch)
			}
		} else {
			valid = false
		}
	}
	if valid {
		return prefix + name
	}
	hash := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%s%s%s_%x", prefix, aliasPrefix, stem.String(), hash[:16])
}

// Parameters is the tool's input schema, which MCP requires to describe an object.
func Parameters(tool Tool) (map[string]any, error) {
	parameters := maps.Clone(tool.Parameters)
	if parameters == nil {
		parameters = map[string]any{}
	}
	if kind, exists := parameters["type"]; exists && kind != "object" {
		return nil, fmt.Errorf("PW tool %q has an input schema with type %v; MCP tools require an object", tool.Name, kind)
	}
	parameters["type"] = "object"
	return parameters, nil
}
