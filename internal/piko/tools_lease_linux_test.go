package piko

import (
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// holdFileLease takes a write lease on path, as a file server does for a client. Another open of the file waits until the lease is given up: asked hears that one does, and giveUp lets it go on.
func holdFileLease(t *testing.T, path string) (asked <-chan os.Signal, giveUp func()) {
	t.Helper()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, unix.SIGIO)
	t.Cleanup(func() { signal.Stop(signals) })
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() { f.Close() })
	_, err = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_WRLCK)
	require.NoError(t, err)
	return signals, func() {
		_, err := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_UNLCK)
		require.NoError(t, err)
	}
}

func TestReadWaitsForALeaseOnTheFile(t *testing.T) {
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	text, picture := filepath.Join(ws, "notes.txt"), filepath.Join(ws, "shot.png")
	require.NoError(t, os.WriteFile(text, []byte("leased contents\n"), 0o600))
	writeTestPNG(t, picture)
	info, err := os.Stat(text)
	require.NoError(t, err)
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Model: "m"})
	contents := func(f *os.File, err error) string {
		if err != nil {
			return err.Error()
		}
		defer f.Close()
		data, err := io.ReadAll(f)
		if err != nil {
			return err.Error()
		}
		return string(data)
	}
	for name, tc := range map[string]struct {
		path string
		read func() string
		want string
	}{
		"ReadFile": {text, func() string { return callTool(t, a, "ReadFile", map[string]any{"path": "notes.txt"}) }, "leased contents"},
		"an edit's line": {text, func() string {
			return strconv.Itoa(serverapi.DiffStartLine(ws, "EditFile", `{"path":"notes.txt","old_string":"leased","new_string":"b"}`))
		}, "1"},
		"a file a prompt names": {text, func() string {
			attached, _ := a.resolveFileRefs("see @notes.txt")
			return attached
		}, "leased contents"},
		"an image a prompt names": {picture, func() string {
			_, images := a.resolveFileRefs("see @shot.png")
			return strconv.Itoa(len(images))
		}, "1"},
		"ReadVideo": {text, func() string {
			result, err := (&ReadVideoTool{workspace: ws}).ExecuteResult(t.Context(), json.RawMessage(`{"path":"notes.txt"}`))
			if err != nil {
				return err.Error()
			}
			return result.Text
		}, "is not a video ReadVideo can read"},
		"a video's frames": {text, func() string {
			return contents(videoRead{tool: &ReadVideoTool{workspace: ws}, path: text, file: info}.open())
		}, "leased contents"},
		"a file preview": {text, func() string {
			return contents(a.openWorkspaceFile(t.Context(), "notes.txt", false))
		}, "leased contents"},
	} {
		t.Run(name, func(t *testing.T) {
			asked, giveUp := holdFileLease(t, tc.path)
			answer := make(chan string, 1)
			go func() { answer <- tc.read() }()
			select {
			case <-asked:
			case <-time.After(5 * time.Second):
				t.Fatal("nothing opened the file")
			}
			giveUp()
			select {
			case got := <-answer:
				require.Contains(t, got, tc.want)
			case <-time.After(5 * time.Second):
				t.Fatal("still waiting after the lease was given up")
			}
		})
	}
}
