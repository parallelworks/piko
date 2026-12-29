//go:build !windows

package piko

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/stretchr/testify/require"
)

// answersAtOnce fails when run is still waiting after a while, and then calls release so that nothing outlives the test.
func answersAtOnce(t *testing.T, run func() string, release func()) string {
	t.Helper()
	answer := make(chan string, 1)
	go func() { answer <- run() }()
	select {
	case got := <-answer:
		return got
	case <-time.After(5 * time.Second):
	}
	release()
	select {
	case got := <-answer:
		require.Fail(t, "waited for something to write to the file", "then answered %q", got)
	case <-time.After(5 * time.Second):
		require.Fail(t, "still waiting after something wrote to the file")
	}
	return ""
}

// toolAnswer is what tool answers, or the error it fails with.
func toolAnswer(t *testing.T, tool ToolImpl, args map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	out, err := tool.Execute(t.Context(), raw)
	if err != nil {
		return err.Error()
	}
	return out
}

// A read of a pipe or a terminal gives nothing until something writes to it, and stopping the turn doesn't end it.
func TestFileToolsRefuseAPipeOrATerminal(t *testing.T) {
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	pipe := filepath.Join(ws, "pipe.ipynb")
	require.NoError(t, syscall.Mkfifo(pipe, 0o600))
	keyboard, terminal, err := pty.Open()
	require.NoError(t, err)
	t.Cleanup(func() { keyboard.Close(); terminal.Close() })
	releases := map[string]func(){
		pipe: func() {
			if f, err := os.OpenFile(pipe, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
				f.Close()
			}
		},
		terminal.Name(): func() { _, _ = keyboard.WriteString("\x04") },
	}
	require.NoError(t, os.Symlink(pipe, filepath.Join(ws, "pipe-link")))
	require.NoError(t, os.Symlink(terminal.Name(), filepath.Join(ws, "terminal-link")))

	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Model: "m"})
	notebooks := testAccess(a.engine, nil, "/")
	notebooks.write.add("/", true)
	for target, names := range map[string][]string{pipe: {"pipe.ipynb", "pipe-link"}, terminal.Name(): {terminal.Name(), "terminal-link"}} {
		for _, name := range names {
			for tool, run := range map[string]func() string{
				"ReadFile": func() string { return callTool(t, a, "ReadFile", map[string]any{"path": name}) },
				"EditFile": func() string {
					return callTool(t, a, "EditFile", map[string]any{"path": name, "old_string": "a", "new_string": "b"})
				},
				"GrepSearch": func() string { return callTool(t, a, "GrepSearch", map[string]any{"path": name, "pattern": "a"}) },
				"NotebookRead": func() string {
					return toolAnswer(t, &NotebookReadTool{workspace: ws, access: notebooks}, map[string]any{"notebook_path": name})
				},
				"NotebookEdit": func() string {
					return toolAnswer(t, &NotebookEditTool{workspace: ws, access: notebooks}, map[string]any{"notebook_path": name, "cell_id": "a", "new_source": "b"})
				},
			} {
				t.Run(tool+" "+filepath.Base(name), func(t *testing.T) {
					require.Contains(t, answersAtOnce(t, run, releases[target]), target+": not a regular file")
				})
			}
		}
	}
	info, err := os.Lstat(pipe)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeNamedPipe, "the pipe is left as it was")
}

// What isn't a regular file but answers a read at once is answered as before.
func TestFileToolsOnDevicesSocketsAndFolders(t *testing.T) {
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	// A socket's path has a short limit, which the test's own folder can pass.
	short, err := os.MkdirTemp("/tmp", "piko")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(short) })
	socket := filepath.Join(fspath.Canonicalize(short), "socket")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { listener.Close() })
	folder := filepath.Join(ws, "folder")
	require.NoError(t, os.Mkdir(folder, 0o700))

	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Model: "m"})
	for target, want := range map[string]string{
		"/dev/null": "(empty file)",
		"/dev/zero": "appears to be a binary file",
		socket:      "open file: open " + socket + ": ",
		folder:      "read file: read " + folder + ": is a directory",
	} {
		link := filepath.Join(ws, filepath.Base(target)+"-link")
		require.NoError(t, os.Symlink(target, link))
		for _, path := range []string{target, link} {
			require.Contains(t, callTool(t, a, "ReadFile", map[string]any{"path": path}), want, path)
		}
	}

	// The others read a file whole, so they take no device, which could go on without end.
	notebooks := testAccess(a.engine, nil, "/")
	notebooks.write.add("/", true)
	for target, want := range map[string]string{
		"/dev/null": "open /dev/null: not a regular file",
		folder:      "read " + folder + ": is a directory",
	} {
		for _, path := range []string{target, filepath.Join(ws, filepath.Base(target)+"-link")} {
			require.Contains(t, callTool(t, a, "EditFile", map[string]any{"path": path, "old_string": "a", "new_string": "b"}), want, path)
			require.Contains(t, toolAnswer(t, &NotebookReadTool{workspace: ws, access: notebooks}, map[string]any{"notebook_path": path}), want, path)
			require.Contains(t, toolAnswer(t, &NotebookEditTool{workspace: ws, access: notebooks}, map[string]any{"notebook_path": path, "cell_id": "a", "new_source": "b"}), want, path)
		}
	}
}
