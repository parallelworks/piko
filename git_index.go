package code

import (
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
)

// maxGitIndexBytes caps what is read of one git index.
const maxGitIndexBytes = 64 << 20

// gitlinkMode is the mode an index gives a submodule's entry.
const gitlinkMode = 0o160000

// indexedSubmodules are the paths an index file records as submodules, which git status and git diff run git in whether or not .gitmodules lists them, reading the shared index a split one names too, from gitDir first as git does. Nothing for a file that doesn't exist; false for one larger than pw code reads or that it can't parse, which git may still read.
func indexedSubmodules(index, gitDir string, hashLen int) ([]string, bool) {
	paths, shared, ok := readGitIndex(index, hashLen)
	if !ok || shared == "" {
		return paths, ok
	}
	// A split index records an entry it changes in place with no name, and git gives it the name of the shared entry its replace bitmap marks, which pw code doesn't read.
	if slices.Contains(paths, "") {
		return nil, false
	}
	base := filepath.Join(gitDir, "sharedindex."+shared)
	if _, err := os.Lstat(base); err != nil {
		base = filepath.Join(filepath.Dir(index), "sharedindex."+shared)
	}
	more, _, ok := readGitIndex(base, hashLen)
	return append(paths, more...), ok
}

// readGitIndex parses an index file, in format version 2, 3 or 4, for its submodule entries and the shared index its link extension names.
func readGitIndex(path string, hashLen int) (gitlinks []string, shared string, ok bool) {
	b, exists := readBytesCapped(path, maxGitIndexBytes+1)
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
	// Given an end-of-entries extension, which index.threads has git write, git reading in threads takes entries from the offsets its table gives rather than in turn.
	if eoie := end - 32; eoie >= 12 && string(b[eoie:eoie+4]) == "EOIE" && binary.BigEndian.Uint32(b[eoie+4:eoie+8]) == 24 {
		return nil, "", false
	}
	// Each entry starts with ten 32-bit stat fields, mode the seventh, then its object name and 16-bit flags.
	const statBytes = 40
	off, previous := 12, ""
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
			if version < 3 {
				return nil, "", false
			}
			off += 2
		}
		var name string
		if version == 4 {
			// The name drops a number of bytes from the previous one's end, then adds what follows.
			strip, n := indexVarint(b[off:end])
			if n == 0 || strip > uint64(len(previous)) {
				return nil, "", false
			}
			off += n
			suffix, next, found := nulTerminated(b, off, end)
			if !found {
				return nil, "", false
			}
			name, off = previous[:len(previous)-int(strip)]+suffix, next
		} else {
			suffix, next, found := nulTerminated(b, off, end)
			if !found {
				return nil, "", false
			}
			// NULs pad the entry, its name's included, to a multiple of eight bytes.
			name, off = suffix, start+((next-1-start)+8)&^7
		}
		// git takes a name's length from its flags below 0xfff and steps over that many bytes, NUL or not.
		if n := int(flags & 0xfff); n != 0xfff && n != len(name) {
			return nil, "", false
		}
		previous = name
		if mode&0o170000 == gitlinkMode {
			gitlinks = append(gitlinks, name)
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

// nulTerminated is the string from off to the next NUL before end, and the offset past that NUL.
func nulTerminated(b []byte, off, end int) (string, int, bool) {
	for i := off; i < end; i++ {
		if b[i] == 0 {
			return string(b[off:i]), i + 1, true
		}
	}
	return "", 0, false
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
