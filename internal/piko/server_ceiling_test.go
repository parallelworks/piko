package piko

import (
	"net/http"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// ceilingExemptRoutes are the mutating routes that deliberately do not answer to
// the remote permission ceiling, each for a reason recorded at its handler:
// interrupting and withdrawing a queued message only ever stop work, rename
// neither runs the agent nor destroys anything, and archive, pin and group only
// stop work and relabel.
var ceilingExemptRoutes = []string{
	"POST /v1/sessions/{id}/interrupt",
	"DELETE /v1/sessions/{id}/queued/{turnId}",
	"POST /v1/sessions/{id}/rename",
	"POST /v1/sessions/{id}/archive",
	"DELETE /v1/sessions/{id}/archive",
	"POST /v1/sessions/{id}/pin",
	"DELETE /v1/sessions/{id}/pin",
	"PUT /v1/sessions/{id}/group",
	"DELETE /v1/sessions/{id}/group",
}

// The ceiling is applied per route by binding X-PW-User on that route's input,
// so a route added later escapes it silently — nothing in the type system, and
// no other test, notices the omission. This walks what is actually registered
// and makes the omission fail here instead of in production, with the exempt
// list forcing a deliberate choice rather than an oversight.
func TestEveryMutatingRouteResolvesRemoteOrigin(t *testing.T) {
	setTestHome(t)
	_, api := humatest.New(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	s.registerRoutes(api)

	checked := 0
	exempted := map[string]bool{}
	for path, item := range api.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{
			http.MethodPost:   item.Post,
			http.MethodPut:    item.Put,
			http.MethodPatch:  item.Patch,
			http.MethodDelete: item.Delete,
		} {
			if op == nil {
				continue
			}
			route := method + " " + path
			if slices.Contains(ceilingExemptRoutes, route) {
				exempted[route] = true
				continue
			}
			checked++
			if !bindsRemoteUser(op) {
				t.Errorf("%s neither binds X-PW-User nor is listed as ceiling-exempt: it would drive a session from a remote origin with no ceiling applied", route)
			}
		}
	}
	// Without this the whole test passes on an empty route set, which is exactly
	// how a guardrail stops guarding anything.
	if checked == 0 {
		t.Fatal("no mutating routes inspected; the walk is not seeing the registered API")
	}
	for _, route := range ceilingExemptRoutes {
		if !exempted[route] {
			t.Errorf("ceiling-exempt %s is not registered; the walk is not seeing the registered API", route)
		}
	}
}

func bindsRemoteUser(op *huma.Operation) bool {
	for _, p := range op.Parameters {
		if p.In == "header" && p.Name == "X-PW-User" {
			return true
		}
	}
	return false
}
