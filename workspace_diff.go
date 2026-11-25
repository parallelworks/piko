package code

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/internal/owngit"
)

const (
	// maxDiffTurns keeps the turn tabs to the newest few; Session still covers older turns.
	maxDiffTurns     = 10
	maxDiffFiles     = 50
	maxDiffFileBytes = 1 << 20
	diffContextLines = 3
	gitDiffTimeout   = 5 * time.Second
	// gitEmptyTree is the base of a repository with no commits yet.
	gitEmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
)

// fileVersion is one side of a file's diff. A large one is listed without its content; a special one, such as a link or a submodule, isn't listed.
type fileVersion struct {
	exists  bool
	large   bool
	special bool
	data    []byte
}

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
			turns = append(turns, serverapi.DiffTurn{Number: number, Prompt: checkpoints[i].Prompt, Diff: capDiffFiles(files)})
		}
	}
	return capDiffFiles(session), turns, nil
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
	var current fileVersion
	if after != nil {
		current, err = checkpointVersion(blobs, *after)
	} else {
		current, err = diskVersion(path)
	}
	if err != nil {
		return serverapi.DiffFile{}, false, err
	}
	f, changed := fileDiff(workspacePath(workspace, path), old, current)
	return f, changed, nil
}

func checkpointVersion(blobs string, state checkpointFile) (fileVersion, error) {
	if !state.Exists {
		return fileVersion{}, nil
	}
	v, err := diskVersion(filepath.Join(blobs, state.Blob))
	if err == nil && !v.exists {
		err = errors.New("a checkpoint's copy of a file is missing")
	}
	return v, err
}

func diskVersion(path string) (fileVersion, error) {
	info, err := os.Lstat(path)
	// A path whose folder was replaced by a file reads as ENOTDIR.
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return fileVersion{}, nil
	}
	if err != nil {
		return fileVersion{}, err
	}
	if !info.Mode().IsRegular() {
		return fileVersion{exists: true, special: true}, nil
	}
	if info.Size() > maxDiffFileBytes {
		return fileVersion{exists: true, large: true}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fileVersion{}, err
	}
	return fileVersion{exists: true, data: data}, nil
}

// workspacePath names path relative to the workspace when it is inside it.
func workspacePath(workspace, path string) string {
	if rel, err := filepath.Rel(workspace, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return path
}

// fileDiff compares two versions of a file; changed is false when they match. A large file is listed as changed without reading it.
func fileDiff(name string, old, current fileVersion) (serverapi.DiffFile, bool) {
	f := serverapi.DiffFile{Path: name, Status: serverapi.DiffModified}
	switch {
	case !old.exists && !current.exists, old.special || current.special:
		return f, false
	case !old.exists:
		f.Status = serverapi.DiffAdded
	case !current.exists:
		f.Status = serverapi.DiffDeleted
	}
	switch {
	case old.large || current.large:
		f.Large = true
	case old.exists && current.exists && bytes.Equal(old.data, current.data):
		return f, false
	case binaryContent(old.data) || binaryContent(current.data):
		f.Binary = true
	default:
		f.Hunks, f.Added, f.Removed = diffHunks(splitDiffLines(old.data), splitDiffLines(current.data))
	}
	return f, true
}

// binaryContent is git's test: a NUL byte in the first 8000 bytes.
func binaryContent(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0
}

// splitDiffLines reads CRLF as LF, as git's worktree copy of a file can hold CRLF where its blob holds LF.
func splitDiffLines(data []byte) []string {
	s := strings.TrimSuffix(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func diffHunks(old, current []string) (hunks []serverapi.DiffHunk, added, removed int) {
	for _, group := range difflib.NewMatcher(old, current).GetGroupedOpCodes(diffContextLines) {
		h := serverapi.DiffHunk{OldStart: group[0].I1 + 1, NewStart: group[0].J1 + 1}
		for _, op := range group {
			if op.Tag == 'e' {
				for _, line := range old[op.I1:op.I2] {
					h.Lines = append(h.Lines, " "+line)
				}
				continue
			}
			for _, line := range old[op.I1:op.I2] {
				h.Lines = append(h.Lines, "-"+line)
			}
			for _, line := range current[op.J1:op.J2] {
				h.Lines = append(h.Lines, "+"+line)
			}
			removed += op.I2 - op.I1
			added += op.J2 - op.J1
		}
		hunks = append(hunks, h)
	}
	return hunks, added, removed
}

func capDiffFiles(files []serverapi.DiffFile) serverapi.DiffSource {
	slices.SortFunc(files, func(a, b serverapi.DiffFile) int { return strings.Compare(a.Path, b.Path) })
	if len(files) <= maxDiffFiles {
		return serverapi.DiffSource{Files: files}
	}
	return serverapi.DiffSource{Files: files[:maxDiffFiles], More: len(files) - maxDiffFiles}
}

// uncommittedDiff is the repository's changes against HEAD, untracked files included, or nil outside a git repository.
func uncommittedDiff(ctx context.Context, workspace string) *serverapi.DiffSource {
	ctx, cancel := context.WithTimeout(ctx, gitDiffTimeout)
	defer cancel()
	root := gitRoot(ctx, workspace)
	if root == "" {
		return nil
	}
	files, err := gitChangedFiles(ctx, root)
	if err != nil {
		return &serverapi.DiffSource{Error: "git could not list the changes: " + err.Error()}
	}
	return &files
}

func gitChangedFiles(ctx context.Context, root string) (serverapi.DiffSource, error) {
	base := "HEAD"
	if _, err := runGitCmd(ctx, root, "rev-parse", "--verify", "--quiet", "HEAD"); err != nil {
		base = gitEmptyTree
	}
	// Optional locks off: a diff must not take index.lock from a git command the user runs meanwhile.
	tracked, err := runGitCmd(ctx, root, "--no-optional-locks", "diff", "--name-only", "--no-renames", "-z", base, "--")
	if err != nil {
		return serverapi.DiffSource{}, err
	}
	untracked, err := runGitCmd(ctx, root, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return serverapi.DiffSource{}, err
	}
	var paths []string
	for _, list := range []string{tracked, untracked} {
		for path := range strings.SplitSeq(list, "\x00") {
			// cat-file --batch reads one path a line.
			if path != "" && !strings.Contains(path, "\n") {
				paths = append(paths, path)
			}
		}
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	more := max(len(paths)-maxDiffFiles, 0)
	paths = paths[:len(paths)-more]
	olds, err := gitBlobs(ctx, root, base, paths)
	if err != nil {
		return serverapi.DiffSource{}, err
	}
	var files []serverapi.DiffFile
	for _, path := range paths {
		current, err := diskVersion(filepath.Join(root, path))
		if err != nil {
			return serverapi.DiffSource{}, err
		}
		if f, changed := fileDiff(path, olds[path], current); changed {
			files = append(files, f)
		}
	}
	return serverapi.DiffSource{Files: files, More: more}, nil
}

// gitBlobs reads each path as base has it in one git process; a path base lacks reads as absent.
func gitBlobs(ctx context.Context, root, base string, paths []string) (map[string]fileVersion, error) {
	var in strings.Builder
	for _, path := range paths {
		in.WriteString(base + ":" + path + "\n")
	}
	cmd := exec.CommandContext(ctx, owngit.Path(), owngit.ReadArgs("cat-file", "--batch")...)
	cmd.Dir, cmd.Env, cmd.Stdin = root, childEnv(), strings.NewReader(in.String())
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	versions, readErr := readBatch(bufio.NewReader(stdout), paths)
	// Draining lets git exit on its own, so Wait reports git's failure over a short read.
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return versions, readErr
}

// readBatch reads cat-file --batch's answer for each path: "<sha> <type> <size>" and the content, or a line with no size, such as "<object> missing".
func readBatch(r *bufio.Reader, paths []string) (map[string]fileVersion, error) {
	versions := make(map[string]fileVersion, len(paths))
	for _, path := range paths {
		header, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		// The sha holds no space, but a missing object's name can.
		_, rest, _ := strings.Cut(strings.TrimSuffix(header, "\n"), " ")
		kind, sizeText, _ := strings.Cut(rest, " ")
		size, err := strconv.ParseInt(sizeText, 10, 64)
		if err != nil {
			versions[path] = fileVersion{}
			continue
		}
		var v fileVersion
		switch {
		case kind != "blob":
			_, err = io.CopyN(io.Discard, r, size+1)
		case size > maxDiffFileBytes:
			v = fileVersion{exists: true, large: true}
			_, err = io.CopyN(io.Discard, r, size+1)
		default:
			buf := make([]byte, size+1)
			_, err = io.ReadFull(r, buf)
			v = fileVersion{exists: true, data: buf[:size]}
		}
		if err != nil {
			return nil, err
		}
		versions[path] = v
	}
	return versions, nil
}
