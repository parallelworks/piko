package code

import (
	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// routeBackend serves its own routes from the daemon and says in /v1/status what it offers.
type routeBackend interface {
	registerRoutes(s *appServer, api huma.API, router chi.Router)
	reportStatus(status *serverapi.Status)
}

var (
	_ routeBackend = nativeBackend{}
	_ routeBackend = claudeCodeBackend{}
)

func (nativeBackend) registerRoutes(*appServer, huma.API, chi.Router) {}

func (nativeBackend) reportStatus(*serverapi.Status) {}
