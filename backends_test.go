package code

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackends(t *testing.T) {
	require.NoError(t, errBackends)
	assert.Equal(t, []string{backendNative, backendClaudeCode}, backends.Names())
	assert.Equal(t, backendClaudeCode, backends.ForModel(serverapi.ClaudeModelPrefix+"sonnet").Name())
	assert.Equal(t, backendNative, backends.ForModel("owner:provider/model").Name())
	assert.Equal(t, backendNative, backends.ForModel("").Name())
}

func TestStatusListsBackends(t *testing.T) {
	_, srv := newTestServer(t)
	status := getJSON[serverapi.Status](t, srv.URL+"/v1/status")
	assert.Equal(t, []string{backendNative, backendClaudeCode}, status.Backends)
}

// Declarations whose "claude-code" or "native" string is not a backend name, keyed by file and declaration name.
var backendLiteralAllowlist = map[string]string{
	"slash_commands.go SlashCommands":        "the /claude-code command's name",
	"server_http_controls.go runCommand":     "the /claude-code command's name",
	"workspace_access.go userSettingsExempt": "the directory Claude Code accounts keep their data in",
	"backends.go backendNative":              "the native backend's name",
}

// Code outside the Claude Code backend's own files asks the backend registry which backend a model or name belongs to,
// and asks a model's backend to answer a helper request.
func TestHostCodeAsksBackendRegistry(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	unused := map[string]bool{}
	for key := range backendLiteralAllowlist {
		unused[key] = true
	}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") || strings.HasPrefix(path, "claude") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			key := path + " " + declName(decl)
			_, allowed := backendLiteralAllowlist[key]
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.Ident:
					if n.Name == "claudeCompletion" {
						t.Errorf("%s: uses claudeCompletion; ask the model's backend instead (helperBackendFor)", fset.Position(n.Pos()))
					}
				case *ast.SelectorExpr:
					if pkg, ok := n.X.(*ast.Ident); ok && pkg.Name == "serverapi" && n.Sel.Name == "IsClaudeModel" {
						t.Errorf("%s: calls serverapi.IsClaudeModel; ask the backend registry instead (runsOnClaudeCode, backends.ForModel)", fset.Position(n.Pos()))
					}
				case *ast.BasicLit:
					value, err := strconv.Unquote(n.Value)
					if n.Kind != token.STRING || err != nil || value != backendNative && value != backendClaudeCode {
						return true
					}
					if allowed {
						delete(unused, key)
						return true
					}
					t.Errorf("%s: spells the backend name %q; use backendNative, backendClaudeCode or the backend registry", fset.Position(n.Pos()), value)
				}
				return true
			})
		}
	}
	for key := range unused {
		t.Errorf("%s no longer spells a backend name; remove it from backendLiteralAllowlist", key)
	}
}

func declName(decl ast.Decl) string {
	switch decl := decl.(type) {
	case *ast.FuncDecl:
		return decl.Name.Name
	case *ast.GenDecl:
		if len(decl.Specs) == 1 {
			if spec, ok := decl.Specs[0].(*ast.ValueSpec); ok && len(spec.Names) == 1 {
				return spec.Names[0].Name
			}
		}
	}
	return ""
}
