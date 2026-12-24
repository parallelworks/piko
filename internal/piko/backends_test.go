package piko

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackends(t *testing.T) {
	require.NoError(t, errBackends)
	assert.Equal(t, []string{backendNative, backendClaudeCode, backendACP}, backends.Names())
	assert.Equal(t, backendClaudeCode, backends.ForModel(serverapi.ClaudeModelPrefix+"sonnet").Name())
	assert.Equal(t, backendACP, backends.ForModel(serverapi.AntigravityModelPrefix+"gemini-4-neon").Name())
	assert.Equal(t, backendNative, backends.ForModel("owner:provider/model").Name())
	assert.Equal(t, backendNative, backends.ForModel("").Name())
}

func TestLaunchWithoutABackendStartsOnTheModelsOwn(t *testing.T) {
	for model, want := range map[string]string{
		serverapi.AntigravityModelPrefix + "gemini-4-carbon": backendACP,
		serverapi.ClaudeModelPrefix + "opus":                 backendClaudeCode,
		"owner:provider/model":                               backendNative,
	} {
		assert.Equal(t, want, launchBackend(t.Context(), nil, model, "", settings.CodeSettings{Backend: backendACP}), model)
	}
	assert.Equal(t, backendNative, launchBackend(t.Context(), nil, "", "research", settings.CodeSettings{Backend: backendACP}))
}

func TestStatusListsBackends(t *testing.T) {
	_, srv := newTestServer(t)
	status := getJSON[serverapi.Status](t, srv.URL+"/v1/status")
	assert.Equal(t, []string{backendNative, backendClaudeCode, backendACP}, status.Backends)
}

// Declarations whose "claude-code" or "native" string is not a backend name, keyed by file and declaration name.
var backendLiteralAllowlist = map[string]string{
	"workspace_access.go userSettingsExempt":          "the directory Claude Code accounts keep their data in",
	"backends.go backendNative":                       "the native backend's name",
	"antigravity_models.go discoverAntigravityModels": "the models' tool-calling mode",
	"backend_commands.go externalLoopRunsCommand":     "the /claude-code command's name",
}

// The Claude Code backend's own functions, which host code reaches through a backend instead.
var claudeCodeOnly = map[string]string{
	"claudeCompletion":     "ask the model's backend instead (helperBackendFor)",
	"handleClaudeUsage":    "ask the model's backend instead (commandBackendFor)",
	"claudeCodeCommands":   "filter through every backend instead (backendPalette)",
	"handleClaudeCode":     "run the command from SlashCommands instead",
	"claudeAccountCommand": "run the command from SlashCommands instead",

	"registerClaudeModelRoutes":         "add the route to registerClaudeCodeRoutes instead, which registerBackendRoutes calls when the backend is registered",
	"registerClaudeAccountRoutes":       "add the route to registerClaudeCodeRoutes instead, which registerBackendRoutes calls when the backend is registered",
	"registerClaudeLoginRoutes":         "add the route to registerClaudeCodeRoutes instead, which registerBackendRoutes calls when the backend is registered",
	"handleClaudeAccountHold":           "add the route to registerClaudeCodeRoutes instead, which registerBackendRoutes calls when the backend is registered",
	"claudeCodeLocallyDisabled":         "let every backend report its status fields instead (statusBackend)",
	"claudecode.Installed":              "let every backend report its status fields instead (statusBackend)",
	"claudecode.LoginTerminalSupported": "let every backend report its status fields instead (statusBackend)",
}

// Code outside the Claude Code backend's own files asks the backend registry which backend a model or name belongs to,
// asks a model's backend to answer a helper request and which slash commands it runs, lets every backend report its
// own status fields, and leaves adding the Claude Code backend's daemon routes to registerClaudeCodeRoutes.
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
					if instead, ok := claudeCodeOnly[n.Name]; ok {
						t.Errorf("%s: uses %s; %s", fset.Position(n.Pos()), n.Name, instead)
					}
				case *ast.SelectorExpr:
					pkg, ok := n.X.(*ast.Ident)
					if !ok {
						return true
					}
					if pkg.Name == "serverapi" && n.Sel.Name == "IsClaudeModel" {
						t.Errorf("%s: calls serverapi.IsClaudeModel; ask the backend registry instead (runsOnClaudeCode, backends.ForModel)", fset.Position(n.Pos()))
					}
					if instead, ok := claudeCodeOnly[pkg.Name+"."+n.Sel.Name]; ok {
						t.Errorf("%s: uses %s.%s; %s", fset.Position(n.Pos()), pkg.Name, n.Sel.Name, instead)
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
