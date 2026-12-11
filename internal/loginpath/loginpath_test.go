//go:build !windows

package loginpath

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewEntries(t *testing.T) {
	current := []string{"/usr/bin", "/bin"}

	assert.Equal(t, []string{"/opt/slurm/bin", "/opt/pbs/bin"},
		NewEntries(current, []string{"/opt/slurm/bin", "/usr/bin", "/opt/pbs/bin"}),
		"entries already present are skipped, order is preserved")

	assert.Equal(t, []string{"/opt/slurm/bin"},
		NewEntries(current, []string{"/opt/slurm/bin", "/opt/slurm/bin"}),
		"duplicates within candidates are collapsed")

	assert.Nil(t, NewEntries(current, []string{"", ".", "relative/dir", "/usr/bin"}),
		"empty, relative, and already-present entries yield nothing")

	assert.Nil(t, NewEntries(current, nil))
}

func writeProfile(t *testing.T, profile string) {
	t.Helper()
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, ".bash_profile"), []byte(profile), 0o600))
	t.Setenv("HOME", home)
}

func TestReadKeepsThePathWhenAProfileBackgroundsAProcess(t *testing.T) {
	writeProfile(t, "sleep 3 &\nexport PATH=\"$PATH:/opt/tools/bin\"\n")

	path, err := Read(t.Context())
	require.NoError(t, err)
	assert.Contains(t, path, "/opt/tools/bin")
}

func TestReadKillsAHungProfileAtTheDeadline(t *testing.T) {
	writeProfile(t, "sleep 30\n")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := Read(ctx)
	require.Error(t, err)
	assert.Less(t, time.Since(start), 2*time.Second, "the hung child dies with bash rather than holding stdout until WaitDelay")
}
