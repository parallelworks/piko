package fspath

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsBashPathsClimbToTheDrives(t *testing.T) {
	for _, c := range [][3]string{
		{`C:\Users\me`, "notes", `C:\Users\me\notes`},
		{`C:\Users\me`, "../you", `C:\Users\you`},
		{`C:\Users\me`, "../../../c/Users", `C:\Users`},
		{`C:\Users\me`, "../../../../d/x", `D:\x`},
		{`C:\Users\me`, "../../../mnt/d/x", `D:\x`},
		{`C:\Users\me`, "/c/x", `C:\x`},
		{"/", "c/Users", `C:\Users`},
		{"/", "mnt/c/Users", `C:\Users`},
		{`\\srv\share\me`, "../../../c/x", `\\srv\share\c\x`},
	} {
		if got := Abs(c[0], c[1]); got != c[2] {
			t.Errorf("Abs(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
	dir := Canonicalize(t.TempDir())
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	fromRoot := strings.ToLower(target[:1]) + filepath.ToSlash(target[2:])
	for _, c := range [][2]string{
		{dir, "/" + fromRoot},
		{dir, "/usr/../" + fromRoot},
		{dir, strings.Repeat("../", strings.Count(dir, `\`)+1) + fromRoot},
		{"/", fromRoot},
	} {
		if got := Walk(c[0], c[1]); got != target {
			t.Errorf("Walk(%q, %q) = %q, want %q", c[0], c[1], got, target)
		}
	}
}
