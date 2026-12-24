//go:build darwin || linux

package ossandbox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGoCacheProgram(t *testing.T) {
	if got, want := (Policy{}).GoCacheProgram("/dir", "/from"), self.path+" __sandbox go-cache /dir /from"; got != want {
		t.Errorf("program = %q, want %q", got, want)
	}
	if got, want := (Policy{}).GoCacheProgram("/a dir", "/the user's"), self.path+` __sandbox go-cache '/a dir' "/the user's"`; got != want {
		t.Errorf("program = %q, want %q", got, want)
	}
	if got := (Policy{}).GoCacheProgram("/dir", `/a "user's"`); got != "" {
		t.Errorf("program = %q for a folder the go command can't be given", got)
	}
	for name, p := range map[string]Policy{"this": {StateDir: filepath.Dir(self.path)}, "the other": {OtherStateDir: filepath.Dir(self.path)}} {
		if got := p.GoCacheProgram("/dir", "/from"); got != "" {
			t.Errorf("program = %q, which %s daemon's state hides", got, name)
		}
	}

	started := self
	t.Cleanup(func() { self = started })
	self.path = filepath.Join(t.TempDir(), "piko")
	if err := os.WriteFile(self.path, []byte("this build"), 0o755); err != nil {
		t.Fatal(err)
	}
	var err error
	if self.info, err = os.Stat(self.path); err != nil {
		t.Fatal(err)
	}
	if (Policy{}).GoCacheProgram("/dir", "/from") == "" {
		t.Error("no program from an unchanged file")
	}
	update := self.path + ".new"
	if err := os.WriteFile(update, []byte("another build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(update, self.path); err != nil {
		t.Fatal(err)
	}
	if got := (Policy{}).GoCacheProgram("/dir", "/from"); got != "" {
		t.Errorf("program = %q once an update replaced it", got)
	}
	if err := os.Remove(self.path); err != nil {
		t.Fatal(err)
	}
	if got := (Policy{}).GoCacheProgram("/dir", "/from"); got != "" {
		t.Errorf("program = %q once it is gone", got)
	}
}
