package piko

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/parallelworks/piko/internal/filediff"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/serverapi"
)

const (
	// maxDiffTurns keeps the turn tabs to the newest few; Session still covers older turns.
	maxDiffTurns     = 10
	maxDiffFileBytes = 1 << 20
	gitDiffTimeout   = 5 * time.Second
)

func (a *Agent) WorkspaceDiff(ctx context.Context) serverapi.WorkspaceDiff {
	var out serverapi.WorkspaceDiff
	checkpoints, blobs, err := a.checkpoints.history()
	if err == nil {
		out.Session, out.Turns, err = checkpointDiffs(checkpoints, blobs, a.workspace)
	}
	if err != nil {
		out.Session = serverapi.DiffSource{Error: err.Error()}
	}
	out.Uncommitted = uncommittedDiff(ctx, a.workspace)
	return out
}

// checkpointDiffs compares each file the session wrote with how it was before the session's first write, and each turn's files with how the turn left them.
func checkpointDiffs(checkpoints []sessionCheckpoint, blobs, workspace string) (serverapi.DiffSource, []serverapi.DiffTurn, error) {
	if len(checkpoints) == 0 {
		return serverapi.DiffSource{}, nil, nil
	}
	first := maps.Clone(checkpoints[0].Earlier)
	if first == nil {
		first = map[string]checkpointFile{}
	}
	for _, cp := range checkpoints {
		for path, state := range cp.Files {
			if _, ok := first[path]; !ok {
				first[path] = state
			}
		}
	}
	var session []serverapi.DiffFile
	for path, before := range first {
		f, changed, err := checkpointFileDiff(blobs, workspace, path, before, nil)
		if err != nil {
			return serverapi.DiffSource{}, nil, err
		}
		if changed {
			session = append(session, f)
		}
	}
	var turns []serverapi.DiffTurn
	for i := len(checkpoints) - 1; i >= 0 && len(turns) < maxDiffTurns; i-- {
		var files []serverapi.DiffFile
		for path, before := range checkpoints[i].Files {
			f, changed, err := checkpointFileDiff(blobs, workspace, path, before, turnAfter(checkpoints, i, path))
			if err != nil {
				return serverapi.DiffSource{}, nil, err
			}
			if changed {
				files = append(files, f)
			}
		}
		if len(files) > 0 {
			number := checkpoints[0].Dropped + i + 1
			turns = append(turns, serverapi.DiffTurn{Number: number, Prompt: checkpoints[i].Prompt, Diff: filediff.Source(files)})
		}
	}
	return filediff.Source(session), turns, nil
}

// turnAfter is how turn i left path: its own record, else the next turn's before-state, else nil for the file as it is now.
func turnAfter(checkpoints []sessionCheckpoint, i int, path string) *checkpointFile {
	if state, ok := checkpoints[i].After[path]; ok {
		return &state
	}
	for _, cp := range checkpoints[i+1:] {
		if state, ok := cp.Files[path]; ok {
			return &state
		}
	}
	return nil
}

// checkpointFileDiff diffs a checkpoint's before-state of path against after, or the file on disk when after is nil.
func checkpointFileDiff(blobs, workspace, path string, before checkpointFile, after *checkpointFile) (serverapi.DiffFile, bool, error) {
	old, err := checkpointVersion(blobs, before)
	if err != nil {
		return serverapi.DiffFile{}, false, err
	}
	var current filediff.Version
	if after != nil {
		current, err = checkpointVersion(blobs, *after)
	} else {
		current, err = diskVersion(path)
	}
	if err != nil {
		return serverapi.DiffFile{}, false, err
	}
	f, changed := filediff.Compare(workspacePath(workspace, path), old, current)
	return f, changed, nil
}

func checkpointVersion(blobs string, state checkpointFile) (filediff.Version, error) {
	if !state.Exists {
		return filediff.Version{}, nil
	}
	v, err := diskVersion(filepath.Join(blobs, state.Blob))
	if err == nil && !v.Exists {
		err = errors.New("a checkpoint's copy of a file is missing")
	}
	return v, err
}

func diskVersion(path string) (filediff.Version, error) {
	return readDiskVersion(path, os.Lstat, os.OpenFile)
}

func readDiskVersion(path string, lstat func(string) (os.FileInfo, error), open func(string, int, os.FileMode) (*os.File, error)) (filediff.Version, error) {
	info, err := lstat(path)
	// A path whose folder was replaced by a file reads as ENOTDIR.
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return filediff.Version{}, nil
	}
	if err != nil {
		return filediff.Version{}, err
	}
	if !info.Mode().IsRegular() {
		return filediff.Version{Exists: true, Special: true}, nil
	}
	if info.Size() > maxDiffFileBytes {
		return filediff.Version{Exists: true, Large: true}, nil
	}
	f, err := open(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return filediff.Version{}, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return filediff.Version{}, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return filediff.Version{}, errors.New("file changed while opening it")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDiffFileBytes+1))
	if err != nil {
		return filediff.Version{}, err
	}
	if len(data) > maxDiffFileBytes {
		return filediff.Version{Exists: true, Large: true}, nil
	}
	return filediff.Version{Exists: true, Data: data}, nil
}

// workspacePath names path relative to the workspace when it is inside it.
func workspacePath(workspace, path string) string {
	if rel, err := filepath.Rel(workspace, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return path
}

// uncommittedDiff is the repository's changes against HEAD, untracked files included, or nil outside a git repository.
func uncommittedDiff(ctx context.Context, workspace string) *serverapi.DiffSource {
	ctx, cancel := context.WithTimeout(ctx, gitDiffTimeout)
	defer cancel()
	files, err := gitChangedFiles(ctx, workspace)
	if errors.Is(err, gitguard.ErrNotWorktree) {
		return nil
	}
	if err != nil {
		return &serverapi.DiffSource{Error: "git could not list the changes: " + err.Error()}
	}
	return &files
}

func gitChangedFiles(ctx context.Context, workspace string) (serverapi.DiffSource, error) {
	view, err := gitguard.NewView(ctx, workspace)
	if err != nil {
		return serverapi.DiffSource{}, err
	}
	defer view.Close()

	base, err := gitDiffBase(ctx, view)
	if err != nil {
		return serverapi.DiffSource{}, err
	}
	tracked, err := view.Run(ctx, "diff", "--raw", "--no-abbrev", "--no-renames", "-z", base, "--")
	if err != nil {
		return serverapi.DiffSource{}, err
	}
	untracked, err := view.Run(ctx, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return serverapi.DiffSource{}, err
	}
	changes, err := parseRawDiff(tracked)
	if err != nil {
		return serverapi.DiffSource{}, err
	}
	for path := range strings.SplitSeq(untracked, "\x00") {
		if _, ok := changes[path]; !ok && path != "" {
			changes[path] = rawDiffEntry{}
		}
	}
	paths, more := filediff.LimitPaths(maps.Keys(changes))
	olds, err := gitBlobs(ctx, view, changes, paths)
	if err != nil {
		return serverapi.DiffSource{}, err
	}
	root, err := os.OpenRoot(view.Root())
	if err != nil {
		return serverapi.DiffSource{}, err
	}
	defer root.Close()
	var files []serverapi.DiffFile
	for _, path := range paths {
		if f, ok := changes[path].gitlinkDiff(path); ok {
			files = append(files, f)
			continue
		}
		// Git found no file, as behind a folder replaced by a link, which the root won't follow out of the checkout.
		var current filediff.Version
		if changes[path].newMode != "000000" {
			if current, err = readDiskVersion(filepath.FromSlash(path), root.Lstat, root.OpenFile); err != nil {
				return serverapi.DiffSource{}, err
			}
		}
		if f, changed := filediff.Compare(path, olds[path], current); changed {
			files = append(files, f)
		}
	}
	return serverapi.DiffSource{Files: files, More: more}, nil
}

func gitDiffBase(ctx context.Context, view *gitguard.View) (string, error) {
	base, err := view.Run(ctx, "rev-parse", "--verify", "--quiet", "HEAD")
	if gitViewExit(err, 1) {
		// An unborn HEAD has no object. Hash the empty tree without writing it, in the repository's object format.
		base, err = view.Run(ctx, "hash-object", "-t", "tree", "--stdin")
	}
	return strings.TrimSpace(base), err
}

func gitViewExit(err error, n int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == n
}

type rawDiffEntry struct{ oldMode, newMode, oldOID, newOID string }

func parseRawDiff(raw string) (map[string]rawDiffEntry, error) {
	changes := make(map[string]rawDiffEntry)
	for raw != "" {
		header, rest, ok := strings.Cut(raw, "\x00")
		path, tail, terminated := strings.Cut(rest, "\x00")
		fields := strings.Fields(strings.TrimPrefix(header, ":"))
		if !ok || !terminated || path == "" || !strings.HasPrefix(header, ":") || len(fields) != 5 {
			return nil, errors.New("unexpected raw Git diff record")
		}
		changes[path] = rawDiffEntry{fields[0], fields[1], fields[2], fields[3]}
		raw = tail
	}
	return changes, nil
}

const rawGitlinkMode = "160000"

// A gitlink names a commit in another repository, not an object this repository should open or fetch.
func (e rawDiffEntry) gitlinkDiff(path string) (serverapi.DiffFile, bool) {
	if e.oldMode != rawGitlinkMode && e.newMode != rawGitlinkMode {
		return serverapi.DiffFile{}, false
	}
	f := serverapi.DiffFile{Path: path, Status: serverapi.DiffModified}
	if e.oldMode == "000000" {
		f.Status = serverapi.DiffAdded
	} else if e.newMode == "000000" {
		f.Status = serverapi.DiffDeleted
	}
	// Raw diff uses a zero new OID for an unstaged change; list it without inventing a target.
	var old, current []string
	if e.oldMode == rawGitlinkMode {
		old = []string{"Subproject commit " + e.oldOID}
	} else if e.oldMode != "000000" {
		return f, true
	}
	if e.newMode == rawGitlinkMode && strings.Trim(e.newOID, "0") != "" {
		current = []string{"Subproject commit " + e.newOID}
	} else if e.newMode != "000000" {
		return f, true
	}
	f.Hunks, f.Added, f.Removed = filediff.Hunks(old, current)
	return f, true
}

func gitBlobs(ctx context.Context, view *gitguard.View, changes map[string]rawDiffEntry, paths []string) (map[string]filediff.Version, error) {
	var in strings.Builder
	var blobs []string
	for _, path := range paths {
		e := changes[path]
		if e.oldMode == "" || e.oldMode == "000000" || e.oldMode == rawGitlinkMode || e.newMode == rawGitlinkMode {
			continue
		}
		in.WriteString(e.oldOID + "\n")
		blobs = append(blobs, path)
	}
	if len(blobs) == 0 {
		return nil, nil
	}
	cmd := view.Command(ctx, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(in.String())
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	versions, readErr := readBatch(bufio.NewReader(stdout), blobs)
	// Draining lets git exit on its own, so Wait reports git's failure over a short read.
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return versions, readErr
}

// Each requested OID came from the tree: a missing blob is an error, not an absent path.
func readBatch(r *bufio.Reader, paths []string) (map[string]filediff.Version, error) {
	versions := make(map[string]filediff.Version, len(paths))
	for _, path := range paths {
		header, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		_, rest, _ := strings.Cut(strings.TrimSuffix(header, "\n"), " ")
		kind, sizeText, _ := strings.Cut(rest, " ")
		size, err := strconv.ParseInt(sizeText, 10, 64)
		if kind != "blob" || err != nil || size < 0 {
			return nil, fmt.Errorf("committed blob unavailable for %q", path)
		}
		var v filediff.Version
		switch {
		case size > maxDiffFileBytes:
			v = filediff.Version{Exists: true, Large: true}
			_, err = io.CopyN(io.Discard, r, size+1)
		default:
			buf := make([]byte, size+1)
			_, err = io.ReadFull(r, buf)
			v = filediff.Version{Exists: true, Data: buf[:size]}
		}
		if err != nil {
			return nil, err
		}
		versions[path] = v
	}
	return versions, nil
}
