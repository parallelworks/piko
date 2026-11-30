package registrybroker

import (
	"regexp"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// Policy is the set of public origins approved for this broker's lifetime.
type Policy struct {
	Registries bool
	GitHub     bool
}

const (
	jsonType = "application/json"
	textType = "text/plain; charset=utf-8"
	zipType  = "application/zip"
	tgzType  = "application/gzip"
)

type route struct {
	url       string
	mediaType string
	accept    string
}

// Match the origin-form request target, not a cleaned or generically unescaped URL.
func (p Policy) route(target string) (route, bool) {
	if len(target) > 1024 || strings.ContainsAny(target, "?#") {
		return route{}, false
	}
	switch {
	case p.Registries && strings.HasPrefix(target, "/go/"):
		return goRoute(strings.TrimPrefix(target, "/go/"))
	case p.Registries && strings.HasPrefix(target, "/npm/"):
		return npmRoute(strings.TrimPrefix(target, "/npm/"))
	case p.GitHub && strings.HasPrefix(target, "/github/"):
		path := strings.TrimPrefix(target, "/github/")
		if githubPath.MatchString(path) && !hasDotSegment(path) {
			return route{"https://api.github.com/" + path, jsonType, "application/vnd.github+json"}, true
		}
	}
	return route{}, false
}

var githubPath = regexp.MustCompile(`^repos/[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?/[A-Za-z0-9_.-]{1,100}(?:/releases(?:/latest|/[1-9][0-9]{0,18}|/tags/[A-Za-z0-9][A-Za-z0-9_.-]{0,127})?)?$`)

func hasDotSegment(path string) bool {
	for part := range strings.SplitSeq(path, "/") {
		if part == "." || part == ".." {
			return true
		}
	}
	return false
}

func goRoute(path string) (route, bool) {
	// cmd/go URL-escapes the ! used for uppercase letters in module proxy paths.
	path = strings.ReplaceAll(path, "%21", "!")
	mod, op, ok := strings.Cut(path, "/@")
	if !ok {
		return route{}, false
	}
	modPath, err := module.UnescapePath(mod)
	if err != nil {
		return route{}, false
	}
	mediaType := ""
	switch op {
	case "latest":
		mediaType = jsonType
	case "v/list":
		mediaType = textType
	default:
		versionFile, ok := strings.CutPrefix(op, "v/")
		if !ok {
			return route{}, false
		}
		i := strings.LastIndexByte(versionFile, '.')
		if i < 0 {
			return route{}, false
		}
		v, err := module.UnescapeVersion(versionFile[:i])
		if err != nil || module.CanonicalVersion(v) != v || module.Check(modPath, v) != nil {
			return route{}, false
		}
		switch versionFile[i:] {
		case ".info":
			mediaType = jsonType
		case ".mod":
			mediaType = textType
		case ".zip":
			mediaType = zipType
		default:
			return route{}, false
		}
	}
	return route{"https://proxy.golang.org/" + path, mediaType, "*/*"}, true
}

var npmPath = regexp.MustCompile(`^(?:@([a-z0-9][a-z0-9._-]*)(?:/|%2[fF]))?([a-z0-9][a-z0-9._-]*)(?:/-/([a-zA-Z0-9._+-]+)\.tgz)?$`)

func npmRoute(path string) (route, bool) {
	m := npmPath.FindStringSubmatch(path)
	if m == nil {
		return route{}, false
	}
	scope, name, archive := m[1], m[2], m[3]
	pkg := name
	if scope != "" {
		pkg = "@" + scope + "/" + name
	}
	if len(pkg) > 214 {
		return route{}, false
	}
	const origin = "https://registry.npmjs.org/"
	if archive == "" {
		return route{origin + strings.Replace(pkg, "/", "%2f", 1), jsonType, "application/vnd.npm.install-v1+json"}, true
	}
	version, ok := strings.CutPrefix(archive, name+"-")
	v := "v" + version
	if !ok || !semver.IsValid(v) || semver.Canonical(v)+semver.Build(v) != v {
		return route{}, false
	}
	return route{origin + pkg + "/-/" + archive + ".tgz", tgzType, "*/*"}, true
}
