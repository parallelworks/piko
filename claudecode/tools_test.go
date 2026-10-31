package claudecode

import (
	"context"
	"encoding/json"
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

func TestToolInputNumbersCompareExactly(t *testing.T) {
	for _, test := range []struct {
		left, right string
		equal       bool
	}{
		{`{"id":9007199254740993}`, `{"id":9007199254740992}`, false},
		{`{"id":1.0}`, `{"id":1}`, true},
		{`{"id":1.23e2}`, `{"id":123}`, true},
		{`{"id":-0.0}`, `{"id":0}`, true},
		{`{"id":0.10000000000000000001}`, `{"id":0.1}`, false},
		{`{"id":1}`, `{"id":"1e0"}`, false},
		{`{"id":[0.0012300,100.0]}`, `{"id":[123e-5,1e2]}`, true},
	} {
		require.Equal(t, test.equal, ToolInputsEqual(json.RawMessage(test.left), json.RawMessage(test.right)), "%s %s", test.left, test.right)
	}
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
