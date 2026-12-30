package piko

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/skilldef"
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

func awaitOpen(t *testing.T, asked <-chan os.Signal) {
	t.Helper()
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing opened the file")
	}
}

// answered is what read answers within a time that is far shorter than Linux takes to end a lease.
func answered(t *testing.T, answer <-chan string) string {
	t.Helper()
	select {
	case got := <-answer:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for the lease")
		return ""
	}
}

func contentsOf(f *os.File, err error) string {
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

// leaseWorkspace is an agent and its workspace, which holds a file of each kind to take a lease on.
func leaseWorkspace(t *testing.T) (*Agent, string) {
	t.Helper()
	setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	writeFileContents(t, ws, map[string]string{
		"notes.txt":   "leased contents\n",
		"cells.ipynb": `{"cells":[{"id":"a","cell_type":"code","source":"one","outputs":[]}],"metadata":{},"nbformat":4,"nbformat_minor":5}`,
	})
	writeTestPNG(t, filepath.Join(ws, "shot.png"))
	return NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Model: "m"}), ws
}

// leasedRead is a read of a file in a leaseWorkspace. want is part of its answer once it has read the file.
type leasedRead struct {
	file string
	read func(ctx context.Context, a *Agent, ws string) string
	want string
}

// turnReads are the reads a turn waits for, and so ends when it is stopped.
func turnReads(t *testing.T) map[string]leasedRead {
	t.Helper()
	run := func(ctx context.Context, tool ToolImpl, args map[string]any) string {
		raw, _ := json.Marshal(args)
		out, err := tool.Execute(ctx, raw)
		if err != nil {
			return err.Error()
		}
		return out
	}
	tool := func(name string, args map[string]any) func(context.Context, *Agent, string) string {
		return func(ctx context.Context, a *Agent, _ string) string {
			return run(ctx, a.currentTools().tool(name), args)
		}
	}
	notebooks := func(a *Agent) *workspaceAccess { return testAccess(a.engine, nil) }
	attach := func(ctx context.Context, a *Agent, prompt string) (string, []modelimage.Attachment) {
		return a.resolveTurnFileRefs(ctx, prompt, fileRefs(prompt), skilldef.Activation{}, false, func(string) {})
	}
	return map[string]leasedRead{
		"ReadFile":   {"notes.txt", tool("ReadFile", map[string]any{"path": "notes.txt"}), "leased contents"},
		"EditFile":   {"notes.txt", tool("EditFile", map[string]any{"path": "notes.txt", "old_string": "leased", "new_string": "edited"}), "replaced 1 occurrence"},
		"GrepSearch": {"notes.txt", tool("GrepSearch", map[string]any{"path": "notes.txt", "pattern": "leased"}), "Found 1 file"},
		"NotebookRead": {"cells.ipynb", func(ctx context.Context, a *Agent, ws string) string {
			return run(ctx, &NotebookReadTool{workspace: ws, access: notebooks(a)}, map[string]any{"notebook_path": "cells.ipynb"})
		}, "1 cells"},
		"NotebookEdit": {"cells.ipynb", func(ctx context.Context, a *Agent, ws string) string {
			return run(ctx, &NotebookEditTool{workspace: ws, access: notebooks(a)}, map[string]any{"notebook_path": "cells.ipynb", "cell_id": "a", "new_source": "two"})
		}, "Replaced cell a"},
		"ReadVideo": {"notes.txt", func(ctx context.Context, _ *Agent, ws string) string {
			return run(ctx, &ReadVideoTool{workspace: ws}, map[string]any{"path": "notes.txt"})
		}, "is not a video ReadVideo can read"},
		"a video's frames": {"notes.txt", func(ctx context.Context, _ *Agent, ws string) string {
			path := filepath.Join(ws, "notes.txt")
			info, err := os.Stat(path)
			if err != nil {
				return err.Error()
			}
			return contentsOf(videoRead{tool: &ReadVideoTool{workspace: ws}, path: path, file: info}.open(ctx))
		}, "leased contents"},
		"a file a prompt names": {"notes.txt", func(ctx context.Context, a *Agent, _ string) string {
			text, _ := attach(ctx, a, "see @notes.txt")
			return text
		}, "leased contents"},
		"an image a prompt names": {"shot.png", func(ctx context.Context, a *Agent, _ string) string {
			_, images := attach(ctx, a, "see @shot.png")
			return strconv.Itoa(len(images)) + " images"
		}, "1 images"},
	}
}

func TestReadWaitsForALeaseOnTheFile(t *testing.T) {
	for name, tc := range turnReads(t) {
		t.Run(name, func(t *testing.T) {
			a, ws := leaseWorkspace(t)
			asked, giveUp := holdFileLease(t, filepath.Join(ws, tc.file))
			answer := make(chan string, 1)
			go func() { answer <- tc.read(t.Context(), a, ws) }()
			awaitOpen(t, asked)
			giveUp()
			require.Contains(t, answered(t, answer), tc.want)
		})
	}
}

func TestStoppedReadEndsItsWaitForALease(t *testing.T) {
	for name, tc := range turnReads(t) {
		t.Run(name, func(t *testing.T) {
			a, ws := leaseWorkspace(t)
			asked, _ := holdFileLease(t, filepath.Join(ws, tc.file))
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			answer := make(chan string, 1)
			go func() { answer <- tc.read(ctx, a, ws) }()
			awaitOpen(t, asked)
			stop()
			require.NotContains(t, answered(t, answer), tc.want)
		})
	}
}

// No one can stop these, and one holds a lock that every turn takes.
func TestReadOutsideATurnTriesALeasedFileOnce(t *testing.T) {
	for name, tc := range map[string]leasedRead{
		"a file preview": {"notes.txt", func(ctx context.Context, a *Agent, _ string) string {
			return contentsOf(a.openWorkspaceFile(ctx, "notes.txt", false))
		}, "no readable file at that path in this session"},
		"an edit's line": {"notes.txt", func(_ context.Context, _ *Agent, ws string) string {
			return strconv.Itoa(serverapi.DiffStartLine(ws, "EditFile", `{"path":"notes.txt","old_string":"leased","new_string":"b"}`))
		}, "0"},
		"what a rewound prompt names": {"notes.txt", func(_ context.Context, a *Agent, _ string) string {
			text, _ := a.resolveFileRefs("see @notes.txt")
			return text
		}, "see @notes.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			a, ws := leaseWorkspace(t)
			holdFileLease(t, filepath.Join(ws, tc.file))
			answer := make(chan string, 1)
			go func() { answer <- tc.read(t.Context(), a, ws) }()
			require.Equal(t, tc.want, answered(t, answer))
		})
	}
}

func TestLeasedPreviewDoesNotHoldUpTheNextTurn(t *testing.T) {
	rig, ls := workflowRig(t, "native", func(workflowRequest) workflowReply { return workflowReply{Text: "done"} }, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
		writeFileContents(t, rig.ws, map[string]string{"notes.txt": "leased contents\n"})
	})
	runner := rig.runner(t, ls.id)
	asked, giveUp := holdFileLease(t, filepath.Join(rig.ws, "notes.txt"))
	preview := make(chan error, 1)
	go func() {
		preview <- newDaemonConn(rig.dial).call(t.Context(), http.MethodGet, "/v1/sessions/"+ls.id+"/workspace-file?path=notes.txt", nil, nil)
	}()
	// Ends the preview if it waits, so that nothing outlives the test.
	t.Cleanup(giveUp)
	awaitOpen(t, asked)
	_, done := drainTurn(t, runner.RunTurnStreaming(t.Context(), "go on", nil))
	require.NotNil(t, done)
	select {
	case err := <-preview:
		require.ErrorContains(t, err, "no readable file at that path in this session")
	case <-time.After(5 * time.Second):
		t.Fatal("the preview is still waiting for the lease")
	}
}

func TestStoppingATurnEndsItsWaitForALease(t *testing.T) {
	for name, tc := range map[string]struct {
		prompt string
		reply  workflowReply
	}{
		"a tool's":       {"read the notes", workflowReply{Tool: "ReadFile", Arguments: `{"path":"notes.txt"}`}},
		"a named file's": {"see @notes.txt", workflowReply{Text: "done"}},
	} {
		t.Run(name, func(t *testing.T) {
			rig, ls := workflowRig(t, "native", func(workflowRequest) workflowReply { return tc.reply }, func(rig *clientTestRig, _ *serverapi.CreateSessionRequest) {
				writeFileContents(t, rig.ws, map[string]string{"notes.txt": "leased contents\n"})
			})
			asked, _ := holdFileLease(t, filepath.Join(rig.ws, "notes.txt"))
			turn := rig.runner(t, ls.id).RunTurnStreaming(t.Context(), tc.prompt, nil)
			awaitOpen(t, asked)
			ls.interrupt()
			ended := make(chan string, 1)
			go func() {
				for range turn {
				}
				ended <- "ended"
			}()
			answered(t, ended)
		})
	}
}

// The opens are real and the time between them isn't, so the leases hold throughout.
func TestFilesOfOneMessageShareTheirWaitForLeases(t *testing.T) {
	a, ws := leaseWorkspace(t)
	writeFileContents(t, ws, map[string]string{"a.txt": "leased a", "b.txt": "leased b", "open.txt": "open contents"})
	for _, name := range []string{"a.txt", "b.txt", "shot.png"} {
		holdFileLease(t, filepath.Join(ws, name))
	}
	synctest.Test(t, func(t *testing.T) {
		start, prompt := time.Now(), "see @a.txt @shot.png @b.txt and @open.txt"
		text, images := a.attachFileRefs(t.Context(), prompt, fileRefs(prompt), func(string) {})
		require.Equal(t, time.Minute, time.Since(start))
		require.Empty(t, images)
		require.NotContains(t, text, "leased")
		require.Contains(t, text, "open contents", "a file no one holds is attached all the same")
	})
}
