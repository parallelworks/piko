package piko

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
)

// listDirectories lists the folders in path, which is absolute or starts at ~; an empty path is the home directory. filter keeps the names that hold it, in any case, those starting with it first.
func listDirectories(ctx context.Context, path, filter string) (*serverapi.Directories, error) {
	home, _ := os.UserHomeDir()
	switch {
	case path == "" || path == "~":
		path = home
	case strings.HasPrefix(path, "~/"):
		path = filepath.Join(home, path[2:])
	}
	if !filepath.IsAbs(path) {
		return nil, invalid(problems.WorkspaceInvalid, "directory must be an absolute path")
	}
	path = filepath.Clean(path)
	resolved, err := resolveDir("directory", path)
	if err != nil {
		return nil, err
	}
	// A session started here reads nothing its deny rules cover, so the listing names none of it either.
	engine := permissions.NewEngine(permissions.ModeReadOnly, nil)
	engine.SetRules(config.Recent(ctx, resolved).PermissionRules())
	denials := pathguard.Denials(engine, resolved)
	if _, _, denied := denials.Match(pathguard.Read, path, resolved); denied {
		return nil, invalid(problems.WorkspaceInvalid, "directory %q is not readable", path)
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return nil, problems.WorkspaceInvalid.Newf("directory %q is not readable", path).WithCause(errors.Join(errInvalidRequest, err))
	}

	filter = strings.ToLower(filter)
	var names []string
	for _, e := range entries {
		name := e.Name()
		if filter != "" && !strings.Contains(strings.ToLower(name), filter) {
			continue
		}
		child := filepath.Join(resolved, name)
		var link os.FileInfo
		if e.Type()&os.ModeSymlink != 0 {
			target, err := os.Stat(child)
			if err != nil || !target.IsDir() {
				continue
			}
			link, _ = e.Info()
		} else if !e.IsDir() {
			continue
		}
		if denials.WalkDenied(child, link) {
			continue
		}
		names = append(names, name)
	}
	if filter != "" {
		slices.SortStableFunc(names, func(a, b string) int {
			return prefixRank(a, filter) - prefixRank(b, filter)
		})
	}

	out := &serverapi.Directories{Path: path, Home: home, Entries: make([]serverapi.Directory, 0, min(len(names), serverapi.MaxDirectories))}
	if len(names) > serverapi.MaxDirectories {
		names, out.Truncated = names[:serverapi.MaxDirectories], true
	}
	for _, name := range names {
		_, err := os.Lstat(filepath.Join(resolved, name, ".git"))
		out.Entries = append(out.Entries, serverapi.Directory{Name: name, Repository: err == nil})
	}
	return out, nil
}

func prefixRank(name, lowerPrefix string) int {
	if strings.HasPrefix(strings.ToLower(name), lowerPrefix) {
		return 0
	}
	return 1
}
