// Package filediff compares file versions for the workspace diff without reading files.
package filediff

import (
	"bytes"
	"iter"
	"slices"
	"strings"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/parallelworks/piko/serverapi"
)

const (
	maxFiles     = 50
	contextLines = 3
)

// Version holds a regular file's content, or marks a large or non-regular file that wasn't read.
// The zero value is a missing file.
type Version struct {
	Exists  bool
	Large   bool
	Special bool
	Data    []byte
}

// Compare reports a change unless the versions match or either is non-regular.
// A large file is listed as changed without comparing its contents.
func Compare(name string, old, current Version) (serverapi.DiffFile, bool) {
	f := serverapi.DiffFile{Path: name, Status: serverapi.DiffModified}
	switch {
	case !old.Exists && !current.Exists, old.Special || current.Special:
		return f, false
	case !old.Exists:
		f.Status = serverapi.DiffAdded
	case !current.Exists:
		f.Status = serverapi.DiffDeleted
	}
	switch {
	case old.Large || current.Large:
		f.Large = true
	case old.Exists && current.Exists && bytes.Equal(old.Data, current.Data):
		return f, false
	case binaryContent(old.Data) || binaryContent(current.Data):
		f.Binary = true
	default:
		f.Hunks, f.Added, f.Removed = Hunks(splitLines(old.Data), splitLines(current.Data))
	}
	return f, true
}

// binaryContent is git's test: a NUL byte in the first 8000 bytes.
func binaryContent(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0
}

// splitLines reads CRLF as LF, as git's worktree copy of a file can hold CRLF where its blob holds LF.
func splitLines(data []byte) []string {
	s := strings.TrimSuffix(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// Hunks compares lines without their line endings and counts changes, excluding context.
func Hunks(old, current []string) (hunks []serverapi.DiffHunk, added, removed int) {
	for _, group := range difflib.NewMatcher(old, current).GetGroupedOpCodes(contextLines) {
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

// Source sorts files in place by path and counts files beyond the display limit.
func Source(files []serverapi.DiffFile) serverapi.DiffSource {
	slices.SortFunc(files, func(a, b serverapi.DiffFile) int { return strings.Compare(a.Path, b.Path) })
	files, more := limit(files)
	return serverapi.DiffSource{Files: files, More: more}
}

// LimitPaths applies the same ordering and limit before reading any file contents.
func LimitPaths(paths iter.Seq[string]) ([]string, int) {
	return limit(slices.Sorted(paths))
}

func limit[T any](files []T) ([]T, int) {
	n := min(len(files), maxFiles)
	return files[:n], len(files) - n
}
