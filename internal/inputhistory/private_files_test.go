package inputhistory

import (
	"os"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRewriteHistoryStaysPrivateOverStaleTmpFile(t *testing.T) {
	setTestState(t)
	ws := t.TempDir()
	path, err := historyFilePath(ws)
	require.NoError(t, err)
	require.NoError(t, appdirs.EnsureParent(path))
	require.NoError(t, os.WriteFile(path, []byte("\"old prompt\"\n"), 0o644))
	require.NoError(t, os.Chmod(path, 0o644))
	require.NoError(t, os.WriteFile(path+".tmp", nil, 0o644))
	require.NoError(t, os.Chmod(path+".tmp", 0o644))

	require.NoError(t, rewriteHistory(path, []tui.InputEntry{{Text: "kept prompt"}}))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	assert.Equal(t, []tui.InputEntry{{Text: "kept prompt"}}, Load(ws))
}
