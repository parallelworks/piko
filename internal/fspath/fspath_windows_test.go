package fspath

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsBashPathsFromAFolder(t *testing.T) {
	for _, c := range []struct{ dir, p, join, abs string }{
		{`C:\Users\me`, "notes", `C:\Users\me\notes`, `C:\Users\me\notes`},
		{`C:\Users\me`, "../you", `C:\Users\you`, `C:\Users\you`},
		{`C:\Users\me`, "/d/x", `D:\x`, `D:\x`},
		{`C:\Users\me`, "../../../c/Users", `C:\Users`, `C:\c\Users`},
		{`C:\Users\me`, "../../../../d/x", `D:\x`, `C:\d\x`},
		{`C:\Users\me`, "../../../mnt/d/x", `D:\x`, `C:\mnt\d\x`},
		{`C:\Users\me`, "/c/../d/x", `D:\x`, `C:\d\x`},
		{`C:\Users\me`, "../../..", "/", `C:\`},
		{`C:\Users\me`, "C:/..", `C:\`, `C:\`},
		{`C:\Users\me`, "C:/../d/x", `C:\d\x`, `C:\d\x`},
		{`C:\`, "..", "/", `C:\`},
		{`C:\Users\me`, "/mnt/c/..", "/mnt", `C:\`},
		{"/", "c/Users", `C:\Users`, `\c\Users`},
		{"/tmp", "../c/Users", `C:\Users`, `\c\Users`},
		{`\\srv\share\me`, "../../../c/x", `\\srv\share\c\x`, `\\srv\share\c\x`},
		{`\\?\C:\ws`, "x", `\\?\C:\ws\x`, `\\?\C:\ws\x`},
	} {
		if got := Join(c.dir, c.p); got != c.join {
			t.Errorf("Join(%q, %q) = %q, want %q", c.dir, c.p, got, c.join)
		}
		if got := Abs(c.dir, c.p); got != c.abs {
			t.Errorf("Abs(%q, %q) = %q, want %q", c.dir, c.p, got, c.abs)
		}
	}
	for p, want := range map[string]string{
		`C:\Users\me`: "/c/Users/me", "D:/": "/d", "/c/Users": "/c/Users", "/": "/", "notes/x": "notes/x",
		`\\srv\share\me`: "//srv/share/me", `\\?\C:\ws`: "//?/C:/ws",
	} {
		if got := BashPath(p); got != want {
			t.Errorf("BashPath(%q) = %q, want %q", p, got, want)
		}
	}
	dir := Canonicalize(t.TempDir())
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	onDrive := strings.ToLower(target[:1]) + filepath.ToSlash(target[2:])
	for _, p := range []string{"target", "/" + onDrive, "/usr/../" + onDrive, strings.Repeat("../", 40) + filepath.ToSlash(target[3:])} {
		if got := Walk(dir, p); got != target {
			t.Errorf("Walk(%q, %q) = %q, want %q", dir, p, got, target)
		}
	}
}

func TestWindowsBashPathsAreNotDrivesToExpandFrom(t *testing.T) {
	const dir, p = `C:\Users\me`, "/d/x"
	if got, want := ExpandFrom(dir, p), `C:\Users\me\d\x`; got != want {
		t.Errorf("ExpandFrom(%q, %q) = %q, want %q", dir, p, got, want)
	}
	if got, want := Abs(dir, p), `D:\x`; got != want {
		t.Errorf("Abs(%q, %q) = %q, want %q", dir, p, got, want)
	}
}
