package piko

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/parallelworks/piko/internal/filediff"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
)

// maxPreviewedHunks is how many files a preview shows the lines of. It names every file, since accepting it restores them all.
const maxPreviewedHunks = 50

// remoteRestore is what restoring a checkpoint's files does where a remote session may write. Close it when done.
type remoteRestore struct {
	root  *os.Root
	files []remoteRestoreFile
	// unchanged are already as the checkpoint has them; an undo records them too, as they can change before it.
	unchanged []remoteRestoreFile
	skipped   []serverapi.RewindSkippedFile
	// skippedPaths are skipped's as the checkpoint names them.
	skippedPaths map[string]bool
}

type remoteRestoreFile struct {
	Path            string
	rel             string
	Target, Current checkpointFile
}

func errRewindReadOnly() error {
	return problems.RewindReadOnly.New("this session can't restore these files remotely")
}

// planRemoteRestore decides every file before any of them changes. A checkpoint can span local turns, one-off approvals
// and worktrees. The caller holds worktreeMu.
func (a *Agent) planRemoteRestore(ctx context.Context, states map[string]checkpointFile) (*remoteRestore, error) {
	workspace := a.cwd()
	if wt := a.worktree.Load(); wt != nil {
		if !fspath.Within(wt.Root, workspace) || lostWorktree(ctx, wt.SessionWorktree, a.workspace) != "" || !wt.Hook && gitrepo.Root(ctx, workspace) != wt.Root {
			return nil, errRewindReadOnly()
		}
	}
	ceiling := remoteCeiling()
	decision := a.engine.DecideForOrigin("WriteFile", nil, true, ceiling)
	if exceedsCeiling(a.engine.Mode(), ceiling) || !decision.Allow || decision.NeedsConfirm {
		return nil, errRewindReadOnly()
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, errRewindReadOnly()
	}
	plan := &remoteRestore{root: root, skippedPaths: map[string]bool{}}
	if err := plan.add(a, workspace, states); err != nil {
		plan.Close()
		return nil, err
	}
	return plan, nil
}

func (r *remoteRestore) Close() { _ = r.root.Close() }

func (r *remoteRestore) add(a *Agent, workspace string, states map[string]checkpointFile) error {
	if !filepath.IsAbs(workspace) || !sameRootDirectory(r.root, workspace) {
		return errRewindReadOnly()
	}
	rules := append(pathguard.Denials(a.engine, workspace), pathguard.Asks(a.engine, workspace)...)
	// Include the owner's settings even when the workspace itself is inside a settings directory.
	settings := pathguard.UserSettingsRoots("")
	for _, path := range slices.Sorted(maps.Keys(states)) {
		rel, reason := a.remoteRestoreTarget(r.root, workspace, path, settings, rules)
		if reason != "" {
			r.skipped = append(r.skipped, serverapi.RewindSkippedFile{Path: workspacePath(workspace, path), Reason: reason})
			r.skippedPaths[path] = true
			continue
		}
		target := states[path]
		if target.Exists {
			if hash, err := hex.DecodeString(target.Blob); err != nil || len(hash) != sha256.Size {
				return errRewindReadOnly()
			}
		}
		current, _, err := readRemoteFile(r.root, rel)
		if err != nil {
			return err
		}
		file := remoteRestoreFile{Path: path, rel: rel, Target: target, Current: current}
		if current == target {
			r.unchanged = append(r.unchanged, file)
		} else {
			r.files = append(r.files, file)
		}
	}
	return nil
}

func (a *Agent) remoteRestoreTarget(root *os.Root, workspace, path string, settings []string, rules pathguard.Rules) (string, serverapi.RewindSkipReason) {
	// A previously active worktree may still live under the current checkout, even after its .git file is gone.
	if a.isolation().blocks(path) || fspath.UnderRoot(path, filepath.Join(workspace, ".agents", "worktrees")) {
		return "", serverapi.RewindSkipOtherCheckout
	}
	rel, err := filepath.Rel(workspace, path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." || filepath.Join(workspace, rel) != path {
		return "", serverapi.RewindSkipOutsideWorkspace
	}
	if fspath.UnderRoot(path, filepath.Join(workspace, ".agents")) || fspath.UnderAnyRoot(path, settings) {
		return "", serverapi.RewindSkipProtected
	}
	if reason := unsafeRewindTarget(root, rel); reason != "" {
		return "", reason
	}
	if reason, _ := pathguard.ProtectedPathReason(workspace, path); reason != "" {
		return "", serverapi.RewindSkipProtected
	}
	if rules.Refuse(workspace, pathguard.Write, path, path) != "" {
		return "", serverapi.RewindSkipDenied
	}
	return rel, ""
}

// revision names what the restore of checkpoint id does and to what, so a preview is accepted only for the same.
func (r *remoteRestore) revision(id string) (string, error) {
	data, err := json.Marshal(struct {
		Checkpoint string
		Files      []remoteRestoreFile
		Skipped    []serverapi.RewindSkippedFile
	}{id, r.files, r.skipped})
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:]), nil
}

// rewindFiles previews the files a rewind to checkpoint id would restore and changes nothing.
func (a *Agent) rewindFiles(ctx context.Context, id string) (serverapi.RewindFiles, error) {
	if remoteCantEdit(a.engine.Mode()) {
		return serverapi.RewindFiles{}, errRewindReadOnly()
	}
	states, blobs, err := a.checkpoints.restoreStates(id)
	if err != nil {
		return serverapi.RewindFiles{}, err
	}
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	plan, err := a.planRemoteRestore(ctx, states)
	if err != nil {
		return serverapi.RewindFiles{}, err
	}
	defer plan.Close()
	changes := []serverapi.DiffFile{}
	for _, file := range plan.files {
		state, data, err := readRemoteFile(plan.root, file.rel)
		if err != nil {
			return serverapi.RewindFiles{}, err
		}
		if state != file.Current {
			return serverapi.RewindFiles{}, problems.RewindFilesChanged.New("a file changed during the preview")
		}
		current := filediff.Version{Exists: state.Exists, Data: data}
		if len(data) > maxDiffFileBytes {
			current = filediff.Version{Exists: true, Large: true}
		}
		target, err := checkpointVersion(blobs, file.Target)
		if err != nil {
			return serverapi.RewindFiles{}, err
		}
		// Only the file's mode may differ, which is listed with no lines.
		change, _ := filediff.Compare(filepath.ToSlash(file.rel), current, target)
		if len(changes) >= maxPreviewedHunks || a.previewDenied(plan.root.Name(), file.Path, file.rel, true) || holdsPrivateKey(current.Data) || holdsPrivateKey(target.Data) {
			change.Hunks = nil
		}
		changes = append(changes, change)
	}
	revision, err := plan.revision(id)
	if err != nil {
		return serverapi.RewindFiles{}, err
	}
	skipped := plan.skipped
	if skipped == nil {
		skipped = []serverapi.RewindSkippedFile{}
	}
	return serverapi.RewindFiles{Revision: revision, Changes: serverapi.DiffSource{Files: changes}, Skipped: skipped}, nil
}

func (a *Agent) restoreRemoteCheckpointFiles(ctx context.Context, dir string, request serverapi.RewindRequest, states map[string]checkpointFile, preserve func(map[string]checkpointFile) error) (restoredFiles, error) {
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	plan, err := a.planRemoteRestore(ctx, states)
	if err != nil {
		return restoredFiles{}, err
	}
	defer plan.Close()
	if request.Revision != "" {
		revision, err := plan.revision(request.CheckpointId)
		if err != nil {
			return restoredFiles{}, err
		}
		if revision != request.Revision {
			return restoredFiles{}, problems.RewindFilesChanged.New("the files changed since the preview")
		}
	}
	if len(plan.skipped) > 0 && (request.Revision == "" || len(plan.files) == 0) {
		return restoredFiles{}, errRewindReadOnly()
	}
	blobs, err := os.OpenRoot(filepath.Join(dir, "blobs"))
	if err != nil {
		return restoredFiles{}, err
	}
	defer blobs.Close()
	before := make(map[string]checkpointFile, len(plan.files)+len(plan.unchanged))
	for _, file := range slices.Concat(plan.files, plan.unchanged) {
		state, err := snapshotRemoteFile(plan.root, dir, file.rel)
		if err != nil {
			return restoredFiles{}, err
		}
		if state != file.Current {
			return restoredFiles{}, problems.RewindFilesChanged.New("a file changed during the restore")
		}
		before[file.Path] = state
	}
	if err := preserve(before); err != nil {
		return restoredFiles{}, err
	}
	for i, file := range plan.files {
		if err := restoreRemoteFile(plan.root, blobs, file.rel, file.Target); err != nil {
			return restoredFiles{count: i}, err
		}
	}
	count := len(plan.files)
	if request.Revision == "" {
		// A client that accepts no preview undoes by whether this is zero, so it counts every file the undo holds.
		count = len(before)
	}
	return restoredFiles{count: count, skipped: plan.skippedPaths}, nil
}

func snapshotRemoteFile(root *os.Root, dir, rel string) (checkpointFile, error) {
	current, data, err := readRemoteFile(root, rel)
	if err != nil || !current.Exists {
		return checkpointFile{}, err
	}
	state, _, err := storeSnapshot(dir, data, current.Mode)
	return state, err
}

func readRemoteFile(root *os.Root, rel string) (checkpointFile, []byte, error) {
	parent, err := rewindParent(root, filepath.Dir(rel), false)
	if errors.Is(err, os.ErrNotExist) {
		return checkpointFile{}, nil, nil
	}
	if err != nil {
		return checkpointFile{}, nil, err
	}
	defer parent.Close()
	name := filepath.Base(rel)
	info, err := parent.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return checkpointFile{}, nil, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return checkpointFile{}, nil, problems.RewindReadOnly.New("a file changed during the restore")
	}
	f, err := parent.Open(name)
	if err != nil {
		return checkpointFile{}, nil, err
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return checkpointFile{}, nil, problems.RewindReadOnly.New("a file changed during the restore")
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return checkpointFile{}, nil, err
	}
	hash := sha256.Sum256(data)
	return checkpointFile{Exists: true, Mode: info.Mode().Perm(), Blob: hex.EncodeToString(hash[:])}, data, nil
}

func unsafeRewindTarget(root *os.Root, rel string) serverapi.RewindSkipReason {
	for dir := filepath.Dir(rel); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return serverapi.RewindSkipNotRegular
		}
		// A nested checkout may be a worktree the session left.
		if _, err := root.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, os.ErrNotExist) {
			return serverapi.RewindSkipOtherCheckout
		}
	}
	if info, err := root.Lstat(rel); errors.Is(err, os.ErrNotExist) || err == nil && info.Mode().IsRegular() {
		return ""
	}
	return serverapi.RewindSkipNotRegular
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
