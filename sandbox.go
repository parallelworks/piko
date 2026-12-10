package code

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func ResolveSandboxedPath(workspace, requestedPath string) (string, error) {
	root := canonicalizePath(workspace)
	resolved := canonicalizeAncestor(absPath(root, requestedPath))
	if resolved != root && !strings.HasPrefix(resolved, root+string(filepath.Separator)) {
		return resolved, fmt.Errorf("%s is outside the workspace %s", resolved, root)
	}
	return resolved, nil
}

// dirSetContains reports whether path is an approved root or, when the root's value marks a subtree, below one.
func dirSetContains(set map[string]bool, path string) bool {
	for dir, subtree := range set {
		// A filesystem root already ends in the separator.
		prefix := strings.TrimSuffix(dir, string(filepath.Separator)) + string(filepath.Separator)
		if path == dir || (subtree && strings.HasPrefix(path, prefix)) {
			return true
		}
	}
	return false
}

type approvedDirectories struct {
	mu      sync.RWMutex
	dirs    map[string]bool
	pending map[string]*pendingDirectoryApproval
}

type pendingDirectoryApproval struct {
	done chan struct{}
}

func newApprovedDirectories(dirs map[string]bool) *approvedDirectories {
	return &approvedDirectories{dirs: nonNilDirSet(dirs), pending: map[string]*pendingDirectoryApproval{}}
}

func (d *approvedDirectories) contains(path string) bool {
	if d == nil {
		return false
	}
	path = canonicalizePath(path)
	d.mu.RLock()
	defer d.mu.RUnlock()
	return dirSetContains(d.dirs, path)
}

func (d *approvedDirectories) add(root string, subtree bool) {
	if d == nil {
		return
	}
	root = canonicalizePath(root)
	d.mu.Lock()
	d.dirs[root] = d.dirs[root] || subtree
	d.mu.Unlock()
}

func (d *approvedDirectories) remove(root string) {
	if d == nil {
		return
	}
	root = canonicalizePath(root)
	d.mu.Lock()
	delete(d.dirs, root)
	d.mu.Unlock()
}

// snapshot copies the approved roots, each with whether everything under it is approved too.
func (d *approvedDirectories) snapshot() map[string]bool {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return maps.Clone(d.dirs)
}

// Exact-path grants and the implicit plan directory are for file tools, not writable shell subtrees.
func (d *approvedDirectories) roots() []string {
	approved := d.snapshot()
	maps.DeleteFunc(approved, func(_ string, subtree bool) bool { return !subtree })
	if dir, err := PlanDir(); err == nil {
		delete(approved, canonicalizeAncestor(dir))
	}
	return slices.Sorted(maps.Keys(approved))
}

func (d *approvedDirectories) begin(root string) (*pendingDirectoryApproval, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if dirSetContains(d.dirs, root) {
		return nil, false
	}
	if pending := d.pending[root]; pending != nil {
		return pending, false
	}
	pending := &pendingDirectoryApproval{done: make(chan struct{})}
	d.pending[root] = pending
	return pending, true
}

func (d *approvedDirectories) finish(root string, pending *pendingDirectoryApproval) {
	d.mu.Lock()
	if current := d.pending[root]; current == pending {
		delete(d.pending, root)
		close(pending.done)
	}
	d.mu.Unlock()
}

func grantRoot(target string) (root string, subtree bool) {
	root, subtree = serverapi.GrantRoot(target)
	return canonicalizePath(root), subtree
}

func canonicalizeAncestor(p string) string {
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

func canonicalizePath(p string) string {
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}
