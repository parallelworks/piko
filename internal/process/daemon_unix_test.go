//go:build !windows

package process

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDaemonEnvAddsTheLoginShellPath(t *testing.T) {
	home := t.TempDir()
	tools := filepath.Join(home, ".local", "bin")
	require.NoError(t, os.WriteFile(filepath.Join(home, ".bash_profile"), []byte(`echo welcome; export PATH="$PATH:`+tools+`"`+"\n"), 0o600))
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")

	var paths []string
	for _, kv := range DaemonEnv(t.Context()) {
		if value, ok := strings.CutPrefix(kv, "PATH="); ok {
			paths = append(paths, value)
		}
	}
	require.Len(t, paths, 1, "PATH is replaced, not duplicated")
	entries := filepath.SplitList(paths[0])
	assert.Equal(t, []string{"/usr/bin", "/bin"}, entries[:2], "the launching PATH keeps precedence")
	assert.Contains(t, entries, tools)
}
