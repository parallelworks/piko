package piko

import (
	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
)

func (claudeCodeBackend) registerRoutes(s *appServer, api huma.API, router chi.Router) {
	s.registerClaudeModelRoutes(api)
	s.registerClaudeAccountRoutes(api)
	s.registerClaudeLoginRoutes(api)
	router.Post("/v1/claude-code/accounts/{name}/hold", s.handleClaudeAccountHold)
}

func (claudeCodeBackend) reportStatus(status *serverapi.Status) {
	status.ClaudeAccounts = true
	status.ClaudeLogin = claudecode.LoginTerminalSupported()
	status.ClaudeAccountRemove = true
	status.ClaudeAccountRename = true
	status.ClaudeInstalled = claudecode.Installed()
	status.ClaudeCodeAllowed = !claudeCodeLocallyDisabled()
}
