package podinit

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestInstallReplacesTheCopyWithOneOnlyItsOwnerCanChange(t *testing.T) {
	src := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(src, []byte("new pw"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pw"), []byte("old pw"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := install(src, dir, "pw"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "pw"))
	if err != nil || string(data) != "new pw" {
		t.Fatalf("installed %q, %v", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("the install left %v behind, %v", entries, err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(filepath.Join(dir, "pw"))
	if err != nil || info.Mode().Perm() != 0o555 {
		t.Fatalf("installed with %v, %v; want 0555", info.Mode(), err)
	}
}

func TestInstallLeavesNothingWhenTheSourceIsMissing(t *testing.T) {
	dir := t.TempDir()
	if err := install(filepath.Join(t.TempDir(), "missing"), dir, "pw"); err == nil {
		t.Fatal("installed a missing binary")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a failed install left %v", entries)
	}
}

func TestInstallCopiesTheGHBesidePWAndDoesWithoutOne(t *testing.T) {
	image := t.TempDir()
	pw := filepath.Join(image, "pw")
	if err := os.WriteFile(pw, []byte("pw"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := installWithGH(pw, dir); err != nil {
		t.Fatalf("an image without gh: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gh")); !os.IsNotExist(err) {
		t.Fatalf("installed a gh the image doesn't have: %v", err)
	}
	if err := os.WriteFile(filepath.Join(image, "gh"), []byte("gh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := installWithGH(pw, dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pw", "gh"} {
		if data, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(data) != name {
			t.Fatalf("installed %s as %q, %v", name, data, err)
		}
	}
}

func TestPathFirstPutsTheInstallBeforeTheImagesOwn(t *testing.T) {
	sep := string(os.PathListSeparator)
	got := PathFirst([]string{"HOME=/home/agent", "PATH=/usr/local/bin" + sep + "/usr/bin"}, "/opt/pw")
	want := []string{"HOME=/home/agent", "PATH=/opt/pw" + sep + "/usr/local/bin" + sep + "/usr/bin"}
	if !slices.Equal(got, want) {
		t.Fatalf("PathFirst = %q, want %q", got, want)
	}
	if got := PathFirst([]string{"HOME=/home/agent"}, "/opt/pw"); !slices.Equal(got, []string{"HOME=/home/agent", "PATH=/opt/pw"}) {
		t.Fatalf("with no PATH, PathFirst = %q", got)
	}
}
