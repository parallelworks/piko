package claudecode

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
)

// A session's settings and token stay out of the temp folder, which a sandboxed command can write.
func TestPrivateDirIsInPwsState(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir, err := privateDir("session-")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := appdirs.StatePath("code-claude")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(dir) != parent {
		t.Errorf("privateDir = %s, want a folder in %s", dir, parent)
	}
	for _, path := range []string{parent, dir} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v; want a folder only its owner opens", path, info, err)
		}
	}
}
