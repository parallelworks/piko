//go:build unix

package piko

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// A write that stops midway, as on a full disk, leaves the file it was replacing whole. A limit on the size of files
// stops the writes here. It holds for a whole process, so they run in one of their own.
func TestAWriteThatStopsMidwayLeavesTheOldFileWhole(t *testing.T) {
	const child = "PIKO_TEST_FILE_SIZE_LIMIT"
	if os.Getenv(child) == "" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
		// The child's folders go with this test's, also when the child is killed.
		cmd.Env = append(os.Environ(), child+"=1", "TMPDIR="+t.TempDir())
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		return
	}

	const limit = 32 << 10
	long := strings.Repeat("x", 2*limit)
	file := func(t *testing.T, name, content string) string {
		path := filepath.Join(t.TempDir(), name)
		testhome.WriteFile(t, path, content)
		return path
	}
	call := func(t *testing.T, tool, path string, args map[string]string) func() error {
		a := NewAgent(AgentConfig{Workspace: filepath.Dir(path), Mode: permissions.ModeAcceptEdits, Notebook: &serverapi.NotebookPairing{Path: path}})
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		return func() error {
			_, err := a.currentTools().tool(tool).Execute(t.Context(), raw)
			return err
		}
	}
	for name, prepare := range map[string]func(t *testing.T) (path string, write func() error){
		"EditFile": func(t *testing.T) (string, func() error) {
			path := file(t, "notes.txt", "old words")
			return path, call(t, "EditFile", path, map[string]string{"path": path, "old_string": "words", "new_string": long})
		},
		"WriteFile": func(t *testing.T) (string, func() error) {
			path := file(t, "notes.txt", "old words")
			return path, call(t, "WriteFile", path, map[string]string{"path": path, "content": long})
		},
		"NotebookEdit": func(t *testing.T) (string, func() error) {
			path := file(t, "demo.ipynb", testNotebook)
			return path, call(t, "NotebookEdit", path, map[string]string{"cell_id": "load", "new_source": long})
		},
		"a rewind": func(t *testing.T) (string, func() error) {
			path := file(t, "notes.txt", long)
			store := newCheckpointStore(NewSessionId(), filepath.Dir(path))
			require.NoError(t, store.begin("shorten it", "", 1, "", nil, 0))
			require.NoError(t, store.beforeWrite(path))
			testhome.WriteFile(t, path, "short words")
			store.end()
			id := store.list(checkpointTestHistory)[0].ID
			return path, func() error {
				_, _, _, _, err := store.rewind(id, serverapi.RewindCode, checkpointTestHistory)
				return err
			}
		},
		"the list of checkpoints": func(t *testing.T) (string, func() error) {
			store := newCheckpointStore(NewSessionId(), t.TempDir())
			require.NoError(t, store.begin("first", "", 1, "", nil, 0))
			store.end()
			dir, err := store.dirPath()
			require.NoError(t, err)
			return filepath.Join(dir, "index.json"), func() error { return store.begin(long, "", 1, "", nil, 0) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			setTestHome(t)
			path, write := prepare(t)
			old, err := os.ReadFile(path)
			require.NoError(t, err)

			var before unix.Rlimit
			require.NoError(t, unix.Getrlimit(unix.RLIMIT_FSIZE, &before))
			lowered := before
			lowered.Cur = limit
			require.NoError(t, unix.Setrlimit(unix.RLIMIT_FSIZE, &lowered))
			err = write()
			require.NoError(t, unix.Setrlimit(unix.RLIMIT_FSIZE, &before))

			require.ErrorIs(t, err, unix.EFBIG, "the write didn't stop midway")
			now, err := os.ReadFile(path)
			require.NoError(t, err)
			if string(now) != string(old) {
				t.Errorf("the file holds %d bytes in place of its old %d", len(now), len(old))
			}
		})
	}
}
