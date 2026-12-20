package claudecode

import "github.com/parallelworks/piko/internal/bridgetool"

// ToolName is stable across catalog changes so imported history keeps its tool identities.
func ToolName(name string) string {
	return bridgetool.WireName(ToolPrefix, name, 128, "approve")
}
