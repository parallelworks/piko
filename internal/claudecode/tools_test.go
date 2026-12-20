package claudecode

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestToolNamesFitClaudeAndKeepIdentities(t *testing.T) {
	names := []string{"ReadFile", "mcp__catalog__admin.tools.list", "mcp__catalog__" + strings.Repeat("x", 128), "approve", "pw_alias_reserved", "mcp__catalog__a/b", "mcp__catalog__a_b", "mcp__catalog__a.b"}
	seen := map[string]bool{}
	for _, name := range names {
		wire := ToolName(name)
		require.Regexp(t, `^[a-zA-Z0-9_-]{1,128}$`, wire)
		require.False(t, seen[wire], "%q collided", name)
		seen[wire] = true
		require.Equal(t, wire, ToolName(name))
	}
	require.Equal(t, ToolPrefix+"ReadFile", ToolName("ReadFile"))
	aliased := strings.TrimPrefix(ToolName("mcp__catalog__admin.tools.list"), ToolPrefix)
	require.NotEqual(t, ToolPrefix+aliased, ToolName(aliased), "a real tool cannot impersonate an alias")
}

func TestToolSchemasFailWithoutPanickingOrChangingDefinitions(t *testing.T) {
	for _, schema := range []map[string]any{nil, {"properties": map[string]any{"value": map[string]any{"type": "integer"}}, "required": []string{"value"}}, {"type": "array"}} {
		tool := Tool{Name: "Schema", Parameters: schema}
		var host *permissionHost
		var err error
		require.NotPanics(t, func() {
			host, err = newPermissionHost(t.Context(), func(context.Context, ToolRequest) (Decision, error) { return Decision{Behavior: "deny"}, nil }, tool)
		})
		if schema != nil && schema["type"] == "array" {
			require.ErrorContains(t, err, `PW tool "Schema"`)
			require.Nil(t, host)
		} else {
			require.NoError(t, err)
			host.close()
		}
		if schema != nil && schema["type"] != "array" {
			require.NotContains(t, schema, "type")
			require.Contains(t, schema, "required")
		}
	}
}

func TestInvalidToolSchemaReturnsRegistrationError(t *testing.T) {
	var host *permissionHost
	var err error
	require.NotPanics(t, func() {
		host, err = newPermissionHost(t.Context(), func(context.Context, ToolRequest) (Decision, error) { return Decision{Behavior: "deny"}, nil }, Tool{Name: "Invalid", Parameters: map[string]any{"type": "object", "properties": make(chan int)}})
	})
	require.ErrorContains(t, err, `register PW tool "Invalid"`)
	require.Nil(t, host)
}
