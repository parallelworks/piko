package claudecode

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"strings"
)

const toolAliasPrefix = "pw_alias_"

// ToolName is stable across catalog changes so imported history keeps its tool identities.
func ToolName(name string) string {
	valid := name != "" && len(ToolPrefix)+len(name) <= 128 && name != "approve" && !strings.HasPrefix(name, toolAliasPrefix)
	var stem strings.Builder
	for _, ch := range name {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-' {
			if stem.Len() < 64 {
				stem.WriteRune(ch)
			}
		} else {
			valid = false
		}
	}
	if valid {
		return ToolPrefix + name
	}
	hash := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%s%s%s_%x", ToolPrefix, toolAliasPrefix, stem.String(), hash[:16])
}

func toolParameters(tool Tool) (map[string]any, error) {
	parameters := maps.Clone(tool.Parameters)
	if parameters == nil {
		parameters = map[string]any{}
	}
	if kind, exists := parameters["type"]; exists && kind != "object" {
		return nil, fmt.Errorf("PW tool %q has an input schema with type %v; Claude tools require an object", tool.Name, kind)
	}
	parameters["type"] = "object"
	return parameters, nil
}
