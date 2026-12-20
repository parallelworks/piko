// Package fspath resolves paths through their symbolic links and checks whether they lie under given directories.
package fspath

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

func ResolveSandboxed(workspace, requestedPath string) (string, error) {
	root := Canonicalize(workspace)
	resolved := CanonicalizeAncestor(Abs(root, requestedPath))
	if resolved != root && !strings.HasPrefix(resolved, root+string(filepath.Separator)) {
		return resolved, fmt.Errorf("%s is outside the workspace %s", resolved, root)
	}
	return resolved, nil
}

func CanonicalizeAncestor(p string) string {
	dir := filepath.Clean(p)
	var missing []string
	for {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			slices.Reverse(missing)
			return filepath.Join(resolved, strings.Join(missing, string(filepath.Separator)))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return p
		}
		missing = append(missing, filepath.Base(dir))
		dir = parent
	}
}

func Canonicalize(p string) string {
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}

func Abs(dir, p string) string {
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p)
}

func UnderAnyRoot(path string, roots []string) bool {
	return slices.ContainsFunc(roots, func(root string) bool { return UnderRoot(path, root) })
}

// Case is folded because a case-insensitive filesystem makes .Agents the same directory.
func UnderRoot(path, root string) bool {
	if len(path) < len(root) || !strings.EqualFold(path[:len(root)], root) {
		return false
	}
	return len(path) == len(root) || path[len(root)] == filepath.Separator
}
