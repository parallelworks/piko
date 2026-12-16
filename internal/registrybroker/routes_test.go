package registrybroker

import (
	"strings"
	"testing"
)

func TestFixedRoutes(t *testing.T) {
	registries := Policy{Registries: true}
	github := Policy{GitHub: true}
	const goOrigin = "https://proxy.golang.org/"
	const npmOrigin = "https://registry.npmjs.org/"
	const ghOrigin = "https://api.github.com/repos/org/repo"
	for _, tc := range []struct {
		target, want string
		policy       Policy
	}{
		{"/go/example.org/pkg/@latest", goOrigin + "example.org/pkg/@latest", registries},
		{"/go/example.org/pkg/@v/list", goOrigin + "example.org/pkg/@v/list", registries},
		{"/go/example.org/%21pkg/@v/v1.0.0.info", goOrigin + "example.org/!pkg/@v/v1.0.0.info", registries},
		{"/go/example.org/pkg/v2/@v/v2.1.0.mod", goOrigin + "example.org/pkg/v2/@v/v2.1.0.mod", registries},
		{"/go/example.org/pkg/@v/v1.0.0.zip", goOrigin + "example.org/pkg/@v/v1.0.0.zip", registries},
		{"/npm/widget", npmOrigin + "widget", registries},
		{"/npm/@org%2Fwidget", npmOrigin + "@org%2fwidget", registries},
		{"/npm/@org/widget", npmOrigin + "@org%2fwidget", registries},
		{"/npm/widget/-/widget-1.0.0.tgz", npmOrigin + "widget/-/widget-1.0.0.tgz", registries},
		{"/npm/@org/widget/-/widget-1.0.0-rc.3.tgz", npmOrigin + "@org/widget/-/widget-1.0.0-rc.3.tgz", registries},
		{"/github/repos/org/repo", ghOrigin, github},
		{"/github/repos/org/repo/releases", ghOrigin + "/releases", github},
		{"/github/repos/org/repo/releases/latest", ghOrigin + "/releases/latest", github},
		{"/github/repos/org/repo/releases/42", ghOrigin + "/releases/42", github},
		{"/github/repos/org/repo/releases/tags/v1.0.0", ghOrigin + "/releases/tags/v1.0.0", github},
	} {
		t.Run(tc.target, func(t *testing.T) {
			got, ok := tc.policy.route(tc.target)
			if !ok || got.url != tc.want {
				t.Fatalf("route = %+v, %t; want %q", got, ok, tc.want)
			}
			opposite := Policy{Registries: !tc.policy.Registries, GitHub: !tc.policy.GitHub}
			for _, denied := range []Policy{{}, opposite} {
				if _, ok := denied.route(tc.target); ok {
					t.Errorf("policy %+v allowed request", denied)
				}
			}
		})
	}
}

func TestUnsupportedRoutes(t *testing.T) {
	p := Policy{Registries: true, GitHub: true}
	for _, target := range []string{
		"/", "/npm/", "https://example.org/npm/pkg", "//example.org/npm/pkg", "/npm/widget?", "/npm/widget?q=widget", "/npm/" + strings.Repeat("a", 1024),
		"/npm/-/whoami", "/npm/_all_docs", "/npm/widget/other", "/npm/widget/-/other-1.0.0.tgz", "/npm/widget/-/widget-latest.tgz", "/npm/../widget", "/npm/@org%2fname%2fother",
		"/go/sumdb/sum.golang.org/supported", "/go/example.org/pkg/@v/main.info", "/go/example.org/pkg/@v/v1.0.0.txt", "/go/example.org/pkg/@v/v1.0.0.zip/", "/go/example.org/../pkg/@latest",
		"/github/graphql", "/github/repos/org/repo/releases/assets/42", "/github/repos/org/repo/issues", "/github/repos/org/..", "/github/repos/org/%2erepo", "/github/repos/org/repo/releases?page=2",
	} {
		if got, ok := p.route(target); ok {
			t.Errorf("route(%q) = %+v; want denied", target, got)
		}
	}
}
