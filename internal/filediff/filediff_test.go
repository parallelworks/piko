package filediff

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/serverapi"
)

func TestHunksNumberTheirLinesWithThreeLinesOfContext(t *testing.T) {
	var old []string
	for i := 1; i <= 20; i++ {
		old = append(old, fmt.Sprintf("line %d", i))
	}
	current := slices.Clone(old)
	current[4] = "line five"
	current = slices.Insert(current, 15, "inserted")

	hunks, added, removed := Hunks(old, current)
	want := []serverapi.DiffHunk{
		{OldStart: 2, NewStart: 2, Lines: []string{" line 2", " line 3", " line 4", "-line 5", "+line five", " line 6", " line 7", " line 8"}},
		{OldStart: 13, NewStart: 13, Lines: []string{" line 13", " line 14", " line 15", "+inserted", " line 16", " line 17", " line 18"}},
	}
	if !reflect.DeepEqual(hunks, want) || added != 2 || removed != 1 {
		t.Errorf("hunks = %+v (+%d -%d)\nwant %+v (+2 -1)", hunks, added, removed, want)
	}
}

func TestCompareReadsCRLFAsLF(t *testing.T) {
	old := Version{Exists: true, Data: []byte("a\nb\n")}
	current := Version{Exists: true, Data: []byte("a\r\nc\r\n")}
	got, changed := Compare("a.txt", old, current)
	want := serverapi.DiffFile{
		Path: "a.txt", Status: serverapi.DiffModified, Added: 1, Removed: 1,
		Hunks: []serverapi.DiffHunk{{OldStart: 1, NewStart: 1, Lines: []string{" a", "-b", "+c"}}},
	}
	if !changed || !reflect.DeepEqual(got, want) {
		t.Errorf("Compare = %+v, %t; want %+v, true", got, changed, want)
	}
}

func TestCompareWithoutHunks(t *testing.T) {
	missing := Version{}
	empty := Version{Exists: true}
	text := Version{Exists: true, Data: []byte("a\n")}
	crlf := Version{Exists: true, Data: []byte("a\r\n")}
	binary := Version{Exists: true, Data: []byte("a\x00b")}
	newBinary := Version{Exists: true, Data: []byte("a\x00c")}
	large := Version{Exists: true, Large: true}
	special := Version{Exists: true, Special: true}
	cases := []struct {
		name         string
		old, current Version
		changed      bool
		want         serverapi.DiffFile
	}{
		{"missing", missing, missing, false, serverapi.DiffFile{Status: serverapi.DiffModified}},
		{"same binary", binary, binary, false, serverapi.DiffFile{Status: serverapi.DiffModified}},
		{"was special", special, text, false, serverapi.DiffFile{Status: serverapi.DiffModified}},
		{"now special", large, special, false, serverapi.DiffFile{Status: serverapi.DiffModified}},
		{"add empty", missing, empty, true, serverapi.DiffFile{Status: serverapi.DiffAdded}},
		{"delete empty", empty, missing, true, serverapi.DiffFile{Status: serverapi.DiffDeleted}},
		{"only line endings", text, crlf, true, serverapi.DiffFile{Status: serverapi.DiffModified}},
		{"changed binary", binary, newBinary, true, serverapi.DiffFile{Status: serverapi.DiffModified, Binary: true}},
		{"binary to text", binary, text, true, serverapi.DiffFile{Status: serverapi.DiffModified, Binary: true}},
		{"add binary", missing, binary, true, serverapi.DiffFile{Status: serverapi.DiffAdded, Binary: true}},
		{"delete large", large, missing, true, serverapi.DiffFile{Status: serverapi.DiffDeleted, Large: true}},
		{"both large", large, large, true, serverapi.DiffFile{Status: serverapi.DiffModified, Large: true}},
		{"binary to large", binary, large, true, serverapi.DiffFile{Status: serverapi.DiffModified, Large: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := Compare("file", tc.old, tc.current)
			tc.want.Path = "file"
			if changed != tc.changed || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Compare = %+v, %t; want %+v, %t", got, changed, tc.want, tc.changed)
			}
		})
	}
}

func TestBinaryContentInspectsOnlyTheFirst8000Bytes(t *testing.T) {
	prefix := strings.Repeat("a", 7999)
	if !binaryContent([]byte(prefix+"\x00")) || binaryContent([]byte(prefix+"a\x00")) {
		t.Error("expected only a NUL within the first 8000 bytes to mark the content as binary")
	}
}

func TestSourcePreservesNilAndEmptyFiles(t *testing.T) {
	for _, files := range [][]serverapi.DiffFile{nil, {}} {
		if got := Source(files); !reflect.DeepEqual(got, serverapi.DiffSource{Files: files}) {
			t.Errorf("Source(%#v) = %#v", files, got)
		}
	}
}

func TestSourceAndLimitPathsSortBeforeCapping(t *testing.T) {
	var files []serverapi.DiffFile
	var paths []string
	for i := 52; i > 0; i-- {
		path := fmt.Sprintf("file%02d", i)
		files = append(files, serverapi.DiffFile{Path: path})
		paths = append(paths, path)
	}
	got := Source(files)
	kept, more := LimitPaths(slices.Values(paths))
	if len(got.Files) != 50 || got.More != 2 || len(kept) != 50 || more != 2 {
		t.Fatalf("Source: %d files, %d more; LimitPaths: %d paths, %d more; want 50 and 2 each", len(got.Files), got.More, len(kept), more)
	}
	for i, file := range got.Files {
		want := fmt.Sprintf("file%02d", i+1)
		if file.Path != want || kept[i] != want {
			t.Errorf("index %d: Source has %q and LimitPaths has %q, want %q", i, file.Path, kept[i], want)
		}
	}
}
