package piko

import (
	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/parallelworks/piko/serverapi"
)

// statusBackend says in /v1/status what it offers.
type statusBackend interface {
	reportStatus(status *serverapi.Status)
}

var (
	_ statusBackend = nativeBackend{}
	_ statusBackend = claudeCodeBackend{}
)

func (nativeBackend) reportStatus(*serverapi.Status) {}

// registerBackendRoutes adds the routes each registered backend serves from the daemon.
func (s *appServer) registerBackendRoutes(api huma.API, router chi.Router) {
	for _, name := range backends.Names() {
		switch name {
		case backendClaudeCode:
			s.registerClaudeCodeRoutes(api, router)
		case backendACP:
			s.registerAntigravityRoutes(api, router)
		}
	}
}
