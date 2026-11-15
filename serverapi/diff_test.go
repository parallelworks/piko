package serverapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The file may hold either pre-edit or post-edit content, so the cases cover both. An anchor
// that could point at a line the hunk does not start on must report 0 instead.
func TestDiffStartLine(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.go"), []byte("line1\nline2\nUNIQUE\nline4"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name, tool, path, old, new string
		replaceAll                 bool
		want                       int
	}{
		{name: "old_string locates the hunk", tool: "EditFile", path: "f.go", old: "UNIQUE", new: "replacement", want: 3},
		{name: "deletion has no new_string", tool: "EditFile", path: "f.go", old: "UNIQUE", new: "", want: 3},
		{name: "new_string not unique", tool: "EditFile", path: "f.go", old: "UNIQUE", new: "line", want: 3},
		{name: "replayed edit falls back to new_string", tool: "EditFile", path: "f.go", old: "GONE", new: "UNIQUE", want: 3},
		{name: "neither string present", tool: "EditFile", path: "f.go", old: "GONE", new: "ALSO_GONE", want: 0},
		{name: "neither string unique", tool: "EditFile", path: "f.go", old: "line", new: "line", want: 0},
		{name: "not an edit", tool: "WriteFile", path: "f.go", old: "UNIQUE", new: "replacement", want: 0},
		{name: "unreadable file", tool: "EditFile", path: "missing.go", old: "UNIQUE", new: "replacement", want: 0},
		// Anchoring on the unrelated "UNIQUE" would number the hunk 2 lines below its start.
		{name: "replace_all anchors on the first old_string", tool: "EditFile", path: "f.go", old: "line", new: "UNIQUE", replaceAll: true, want: 1},
		{name: "replace_all with old_string gone", tool: "EditFile", path: "f.go", old: "GONE", new: "UNIQUE", replaceAll: true, want: 0},
		// Post-edit, a new_string containing old_string leaves old_string inside the new hunk.
		{name: "new_string containing old_string", tool: "EditFile", path: "f.go", old: "UNIQUE", new: "line2\nUNIQUE", want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, err := json.Marshal(map[string]any{
				"path": tt.path, "old_string": tt.old, "new_string": tt.new, "replace_all": tt.replaceAll,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := DiffStartLine(dir, tt.tool, string(args)); got != tt.want {
				t.Errorf("DiffStartLine = %d, want %d", got, tt.want)
			}
		})
	}
}

// A transcript edits the same few files many times over, and numbering its edits reads each once.
func TestEditedFilesReadAFileOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.go")
	if err := os.WriteFile(path, []byte("line1\nline2\nUNIQUE\nline4"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := `{"path":"f.go","old_string":"GONE","new_string":"UNIQUE"}`
	missing := `{"path":"missing.go","old_string":"GONE","new_string":"UNIQUE"}`
	files := EditedFiles{}
	if got := files.DiffStartLine(dir, "EditFile", args); got != 3 {
		t.Fatalf("DiffStartLine = %d, want 3", got)
	}
	if got := files.DiffStartLine(dir, "EditFile", missing); got != 0 {
		t.Fatalf("DiffStartLine of a missing file = %d, want 0", got)
	}

	if err := os.WriteFile(path, []byte("UNIQUE\nline2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "missing.go"), []byte("UNIQUE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := files.DiffStartLine(dir, "EditFile", args); got != 3 {
		t.Errorf("a file already read was read again: line %d, want 3", got)
	}
	if got := files.DiffStartLine(dir, "EditFile", missing); got != 0 {
		t.Errorf("a file already found missing was looked for again: line %d, want 0", got)
	}
	if got := DiffStartLine(dir, "EditFile", args); got != 1 {
		t.Errorf("DiffStartLine with no files kept = %d, want 1", got)
	}
	if got := (EditedFiles{}).DiffStartLine(dir, "EditFile", args); got != 1 {
		t.Errorf("another transcript's read = %d, want 1", got)
	}
}

// The session preview has no workspace, so a relative edit path must not be
// resolved against wherever the CLI happens to be running.
func TestDiffStartLineNeedsAWorkspace(t *testing.T) {
	decoy := t.TempDir()
	body := []byte("package main\n\nfunc Load() error {\n\treturn err\n}\n")
	if err := os.WriteFile(filepath.Join(decoy, "config.go"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(decoy)

	args := `{"path":"config.go","old_string":"return nil","new_string":"return err"}`
	if got := DiffStartLine("", "EditFile", args); got != 0 {
		t.Errorf("an empty workspace read ./config.go and reported line %d, want 0", got)
	}
	if got := DiffStartLine(decoy, "EditFile", args); got != 4 {
		t.Errorf("DiffStartLine inside the workspace = %d, want 4", got)
	}
}
