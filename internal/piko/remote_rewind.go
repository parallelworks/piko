package piko

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/problems"
)

// A checkpoint can span local turns, one-off approvals and worktrees. Check every target before changing any of them.
func (a *Agent) restoreRemoteCheckpointFiles(ctx context.Context, dir string, states map[string]checkpointFile, preserve func(map[string]checkpointFile) error) (int, error) {
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	refused := problems.RewindReadOnly.New("this session can't restore these files remotely")
	workspace := a.cwd()
	if wt := a.worktree.Load(); wt != nil {
		if !pathWithin(wt.Root, workspace) || lostWorktree(ctx, wt.SessionWorktree, a.workspace) != "" || !wt.Hook && gitRoot(ctx, workspace) != wt.Root {
			return 0, refused
		}
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return 0, refused
	}
	defer root.Close()
	if !filepath.IsAbs(workspace) || !sameRootDirectory(root, workspace) {
		return 0, refused
	}
	rules := append(newPathDenials(a.engine, workspace), newPathAsks(a.engine, workspace)...)
	// Include the owner's settings even when the workspace itself is inside a settings directory.
	settings := userSettingsRoots("")
	type target struct {
		rel   string
		state checkpointFile
	}
	targets := make([]target, 0, len(states))
	for _, path := range slices.Sorted(maps.Keys(states)) {
		rel, err := filepath.Rel(workspace, path)
		if err != nil || !filepath.IsLocal(rel) || rel == "." || filepath.Join(workspace, rel) != path || a.isolation().blocks(path) {
			return 0, refused
		}
		// A previously active worktree may still live under the current checkout, even after its .git file is gone.
		if fspath.UnderRoot(path, filepath.Join(workspace, ".agents")) || fspath.UnderAnyRoot(path, settings) || !safeRewindTarget(root, rel) {
			return 0, refused
		}
		if reason, _ := protectedPathReason(workspace, path); reason != "" || rules.refuse(workspace, accessWrite, path, path) != "" {
			return 0, refused
		}
		state := states[path]
		if state.Exists {
			if hash, err := hex.DecodeString(state.Blob); err != nil || len(hash) != sha256.Size {
				return 0, refused
			}
		}
		targets = append(targets, target{rel, state})
	}
	ceiling := remoteCeiling()
	decision := a.engine.DecideForOrigin("WriteFile", nil, true, ceiling)
	if exceedsCeiling(a.engine.Mode(), ceiling) || !decision.Allow || decision.NeedsConfirm {
		return 0, refused
	}
	blobs, err := os.OpenRoot(filepath.Join(dir, "blobs"))
	if err != nil {
		return 0, err
	}
	defer blobs.Close()
	before := make(map[string]checkpointFile, len(targets))
	for _, target := range targets {
		state, err := snapshotRemoteFile(root, dir, target.rel)
		if err != nil {
			return 0, err
		}
		before[filepath.Join(workspace, target.rel)] = state
	}
	if err := preserve(before); err != nil {
		return 0, err
	}
	for i, target := range targets {
		if err := restoreRemoteFile(root, blobs, target.rel, target.state); err != nil {
			return i, err
		}
	}
	return len(targets), nil
}

func snapshotRemoteFile(root *os.Root, dir, rel string) (checkpointFile, error) {
	parent, err := rewindParent(root, filepath.Dir(rel), false)
	if errors.Is(err, os.ErrNotExist) {
		return checkpointFile{}, nil
	}
	if err != nil {
		return checkpointFile{}, err
	}
	defer parent.Close()
	name := filepath.Base(rel)
	info, err := parent.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return checkpointFile{}, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return checkpointFile{}, problems.RewindReadOnly.New("a file changed during the restore")
	}
	f, err := parent.Open(name)
	if err != nil {
		return checkpointFile{}, err
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return checkpointFile{}, problems.RewindReadOnly.New("a file changed during the restore")
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return checkpointFile{}, err
	}
	state, _, err := storeSnapshot(dir, data, info.Mode())
	return state, err
}

func safeRewindTarget(root *os.Root, rel string) bool {
	for dir := filepath.Dir(rel); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return false
		}
		// A nested checkout may be a worktree the session left.
		if _, err := root.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	info, err := root.Lstat(rel)
	return errors.Is(err, os.ErrNotExist) || err == nil && info.Mode().IsRegular()
}

// OpenRoot follows symlinks. Compare the pinned handle to the original, canonical spelling before using it.
func sameRootDirectory(root *os.Root, path string) bool {
	pinned, err := root.Stat(".")
	if err != nil {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, pinned) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && resolved == path
}

// MkdirAll could follow a newly planted symlink into a protected folder within the workspace.
func rewindParent(root *os.Root, dir string, create bool) (*os.Root, error) {
	parent, err := root.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	path := root.Name()
	for part := range strings.SplitSeq(dir, string(filepath.Separator)) {
		if part == "." {
			continue
		}
		next, err := parent.OpenRoot(part)
		if create && errors.Is(err, os.ErrNotExist) {
			if err = parent.Mkdir(part, 0o755); err == nil {
				next, err = parent.OpenRoot(part)
			}
		}
		parent.Close()
		if err != nil {
			return nil, err
		}
		path = filepath.Join(path, part)
		if !sameRootDirectory(next, path) {
			next.Close()
			return nil, problems.RewindReadOnly.New("a folder changed during the restore")
		}
		parent = next
	}
	return parent, nil
}

func restoreRemoteFile(root, blobs *os.Root, rel string, state checkpointFile) error {
	dir, name := filepath.Dir(rel), filepath.Base(rel)
	parent, err := rewindParent(root, dir, state.Exists)
	if !state.Exists && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer parent.Close()
	if !sameRootDirectory(parent, filepath.Join(root.Name(), dir)) {
		return problems.RewindReadOnly.New("a folder changed during the restore")
	}
	if !state.Exists {
		if err := parent.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := blobs.ReadFile(state.Blob)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(data)
	if hex.EncodeToString(hash[:]) != state.Blob {
		return errors.New("checkpoint file is corrupt")
	}
	// Truncating a hard link or chmodding the destination by name could change a file outside the root.
	tmp := ".rewind-" + rand.Text()
	f, err := parent.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(state.Mode.Perm())
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = parent.Rename(tmp, name)
	}
	if err != nil {
		return errors.Join(err, parent.Remove(tmp))
	}
	return nil
}
