package gitindex

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"

	"github.com/parallelworks/piko/internal/regularfile"
)

// maxGitIndexBytes caps what is read of one git index.
const maxGitIndexBytes = 64 << 20

// gitlinkMode is the mode an index gives a submodule's entry.
const gitlinkMode = 0o160000

// Submodules returns the paths an index records as gitlinks, including those in
// its shared index. It looks in gitDir for the shared index before falling back
// to the index file's directory. An unreadable or missing file contributes no
// paths; an oversized or unsupported index returns false.
func Submodules(index, gitDir string, hashLen int) ([]string, bool) {
	paths, shared, ok := readGitIndex(index, hashLen, true)
	if !ok || shared == "" {
		return paths, ok
	}
	// A split index records an entry it changes in place with no name, and git gives it the name of the shared entry its replace bitmap marks, which piko doesn't read.
	if slices.Contains(paths, "") {
		return nil, false
	}
	base := filepath.Join(gitDir, "sharedindex."+shared)
	if _, err := os.Lstat(base); err != nil {
		base = filepath.Join(filepath.Dir(index), "sharedindex."+shared)
	}
	more, _, ok := readGitIndex(base, hashLen, true)
	return append(paths, more...), ok
}

// SharedIndex returns the hexadecimal object name in the index's link extension,
// without collecting submodule paths. It returns an empty name if the index is
// missing, unreadable, or has no shared index, and false if parsing fails.
func SharedIndex(index string, hashLen int) (string, bool) {
	_, shared, ok := readGitIndex(index, hashLen, false)
	return shared, ok
}

// readGitIndex parses an index file, in format version 2, 3 or 4, for its submodule entries and the shared index its link extension names.
func readGitIndex(path string, hashLen int, wantPaths bool) (gitlinks []string, shared string, ok bool) {
	b, exists := regularfile.ReadCapped(path, maxGitIndexBytes+1)
	if !exists {
		return nil, "", true
	}
	if len(b) > maxGitIndexBytes || len(b) < 12+hashLen || string(b[:4]) != "DIRC" {
		return nil, "", false
	}
	version, count := binary.BigEndian.Uint32(b[4:8]), binary.BigEndian.Uint32(b[8:12])
	if version < 2 || version > 4 {
		return nil, "", false
	}
	end := len(b) - hashLen
	off, previousLen := 12, 0
	var previous []byte
	if !wantPaths && !bytes.Contains(b[off:end], []byte("link")) {
		return nil, "", true
	}
	// A threaded index gives Git offsets for the entries; only the extensions can be read without following those offsets.
	if eoie := end - (12 + hashLen); eoie >= 12 && string(b[eoie:eoie+4]) == "EOIE" && binary.BigEndian.Uint32(b[eoie+4:eoie+8]) == uint32(4+hashLen) {
		off = int(binary.BigEndian.Uint32(b[eoie+8 : eoie+12]))
		if wantPaths || off < 12 || off > eoie {
			return nil, "", false
		}
		count = 0
	}
	// Each entry starts with ten 32-bit stat fields, mode the seventh, then its object name and 16-bit flags.
	const statBytes = 40
	for range count {
		start := off
		if off+statBytes+hashLen+2 > end {
			return nil, "", false
		}
		mode := binary.BigEndian.Uint32(b[off+24 : off+28])
		off += statBytes + hashLen
		flags := binary.BigEndian.Uint16(b[off : off+2])
		off += 2
		if flags&0x4000 != 0 {
			if version < 3 || off+2 > end {
				return nil, "", false
			}
			off += 2
		}
		prefix := 0
		if version == 4 {
			// The name drops a number of bytes from the previous one's end, then adds what follows.
			strip, n := indexVarint(b[off:end])
			if n == 0 || strip > uint64(previousLen) {
				return nil, "", false
			}
			prefix, off = previousLen-int(strip), off+n
		}
		length := bytes.IndexByte(b[off:end], 0)
		if length < 0 {
			return nil, "", false
		}
		previousLen = prefix + length
		// git takes a name's length from its flags below 0xfff and steps over that many bytes, NUL or not.
		if n := int(flags & 0xfff); n != 0xfff && n != previousLen {
			return nil, "", false
		}
		if wantPaths {
			previous = append(previous[:prefix], b[off:off+length]...)
			if mode&0o170000 == gitlinkMode {
				gitlinks = append(gitlinks, string(previous))
			}
		}
		off += length + 1
		if version != 4 {
			// NULs pad the entry, its name's included, to a multiple of eight bytes.
			off = start + (off-start+7)&^7
		}
	}
	for off+8 <= end {
		signature, size := string(b[off:off+4]), int(binary.BigEndian.Uint32(b[off+4:off+8]))
		off += 8
		if size < 0 || size > end-off {
			return nil, "", false
		}
		if signature == "link" && size >= hashLen {
			shared = hex.EncodeToString(b[off : off+hashLen])
		}
		off += size
	}
	return gitlinks, shared, true
}

// indexVarint decodes git's offset varint (varint.c), returning the bytes read, 0 when it overflows or runs out.
func indexVarint(b []byte) (uint64, int) {
	if len(b) == 0 {
		return 0, 0
	}
	c := b[0]
	val, n := uint64(c&127), 1
	for c&128 != 0 {
		val++
		if val == 0 || val>>57 != 0 || n == len(b) {
			return 0, 0
		}
		c = b[n]
		n++
		val = val<<7 + uint64(c&127)
	}
	return val, n
}
