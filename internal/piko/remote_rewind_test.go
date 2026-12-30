package piko

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func rewindSession(t *testing.T, rig *clientTestRig) *liveSession {
	t.Helper()
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{
		Workspace: fspath.Canonicalize(t.TempDir()), Model: "o:p/m", PermissionMode: "accept-edits", RemoteControl: new(true),
	}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	return ls
}

func checkpointEdits(t *testing.T, a *Agent, files ...string) string {
	t.Helper()
	if err := a.checkpoints.begin("edit", "", len(a.snapshotMessages()), "", nil, 0); err != nil {
		t.Fatal(err)
	}
	a.appendMessage(parallelworks.ChatMessage{Role: "user", Content: "edit"})
	for _, path := range files {
		if err := a.checkpoints.beforeWrite(path); err != nil {
			t.Fatal(err)
		}
		testhome.WriteFile(t, path, "after")
	}
	a.checkpoints.end()
	return a.RewindCheckpoints()[0].ID
}

func requireRemoteRewind(t *testing.T, rig *clientTestRig, ls *liveSession, id string, mode serverapi.RewindMode, want int) {
	t.Helper()
	status, body := remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.currentId()+"/rewind", serverapi.RewindRequest{CheckpointId: id, Mode: mode})
	if want < 0 {
		if status != http.StatusForbidden || !strings.Contains(string(body), "rewind_read_only") {
			t.Fatalf("expected a file restore refusal, got %d: %s", status, body)
		}
		return
	}
	var result serverapi.RewindResponse
	if status != http.StatusOK || json.Unmarshal(body, &result) != nil || result.Mode != mode || result.FilesRestored != want {
		t.Fatalf("expected %d files restored, got %d: %s", want, status, body)
	}
}

func requireRewindContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("%s: got %q, %v; want %q", path, data, err, want)
	}
}

func TestRemoteRewindCapability(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	status, body := remoteRequest(t, rig, http.MethodGet, "/v1/status", nil)
	var daemon serverapi.Status
	if status != http.StatusOK || json.Unmarshal(body, &daemon) != nil || !daemon.RemoteRewindCode {
		t.Fatalf("daemon status: %d %s", status, body)
	}
}

func TestRemoteRewindChecksCurrentMode(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls := rewindSession(t, rig)
	a := ls.agent
	path := filepath.Join(a.cwd(), "edit.txt")
	testhome.WriteFile(t, path, "before")
	id := checkpointEdits(t, a, path)
	for _, mode := range []permissions.Mode{permissions.ModeReadOnly, permissions.ModePlan} {
		a.engine.SetMode(mode)
		requireRemoteRewind(t, rig, ls, id, serverapi.RewindCode, -1)
		requireRemoteRewind(t, rig, ls, id, serverapi.RewindCodeAndConversation, -1)
	}
	requireRewindContent(t, path, "after")
	if len(a.ConversationHistory()) != 1 || !a.RewindCheckpoints()[0].HasChanges {
		t.Fatal("a refused rewind changed the conversation or discarded the checkpoint")
	}
	requireRemoteRewind(t, rig, ls, id, serverapi.RewindConversation, 0)
	requireRewindContent(t, path, "after")
	if len(a.ConversationHistory()) != 0 {
		t.Fatal("conversation was not rewound")
	}
	id = checkpointEdits(t, a, path)
	testhome.WriteFile(t, path, "later")
	if _, err := a.Rewind(t.Context(), id, serverapi.RewindCode); err != nil {
		t.Fatal(err)
	}
	requireRewindContent(t, path, "after")
}

func TestRemoteRewindKeepsRemoteDriveGates(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls := rewindSession(t, rig)
	path := filepath.Join(ls.agent.cwd(), "new.txt")
	id := checkpointEdits(t, ls.agent, path)
	check := func(code string) {
		t.Helper()
		status, body := remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.currentId()+"/rewind", serverapi.RewindRequest{CheckpointId: id, Mode: serverapi.RewindCode})
		if status != http.StatusForbidden || !strings.Contains(string(body), code) {
			t.Fatalf("expected %s, got %d: %s", code, status, body)
		}
		requireRewindContent(t, path, "after")
	}
	ls.agent.SetRemoteControl(false)
	check("remote_control_off")
	ls.agent.SetRemoteControl(true)
	ls.agent.engine.SetMode(permissions.ModeBypass)
	check("above_remote_ceiling")
}

func TestRemoteRewindReplacesHardLink(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls := rewindSession(t, rig)
	path := filepath.Join(ls.agent.cwd(), "edit.txt")
	testhome.WriteFile(t, path, "before")
	id := checkpointEdits(t, ls.agent, path)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.Link(path, outside); err != nil {
		t.Fatal(err)
	}
	requireRemoteRewind(t, rig, ls, id, serverapi.RewindCode, 1)
	requireRewindContent(t, path, "before")
	requireRewindContent(t, outside, "after")
}

func TestRemoteRewindRestoresWorkspaceFiles(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls := rewindSession(t, rig)
	a := ls.agent
	path := filepath.Join(a.cwd(), "sub", "edit.txt")
	created := filepath.Join(a.cwd(), "new.txt")
	testhome.WriteFile(t, path, "before")
	id := checkpointEdits(t, a, path, created)
	checkpointEdits(t, a, path)
	if err := os.RemoveAll(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	requireRemoteRewind(t, rig, ls, id, serverapi.RewindCodeAndConversation, 2)
	requireRewindContent(t, path, "before")
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatalf("created file remains: %v", err)
	}
	if points := a.RewindCheckpoints(); len(a.ConversationHistory()) != 0 || len(points) != 1 || !points[0].Timeline {
		t.Fatal("expected only the saved timeline after rewind")
	}
}

func TestRemoteRewindChecksEveryTargetBeforeRestoring(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	for _, name := range []string{"outside", "linked file", "linked parent", "nested checkout", ".agents/settings.json", ".git/config", ".aws/credentials", ".mcp.json", "deny", "ask", "tool"} {
		t.Run(name, func(t *testing.T) {
			ls := rewindSession(t, rig)
			a := ls.agent
			first := filepath.Join(a.cwd(), "000.txt")
			testhome.WriteFile(t, first, "before")
			id := checkpointEdits(t, a, first)
			path := filepath.Join(a.cwd(), "z", "file.txt")
			switch name {
			case "outside":
				path = filepath.Join(t.TempDir(), "outside.txt")
			case "nested checkout":
				testhome.WriteFile(t, filepath.Join(a.cwd(), "z", ".git"), "gitdir: elsewhere")
			case ".agents/settings.json", ".git/config", ".aws/credentials", ".mcp.json":
				path = filepath.Join(a.cwd(), name)
			case "linked parent":
				testhome.WriteFile(t, path, "before")
			}
			checkpointEdits(t, a, path)
			switch name {
			case "linked parent", "linked file":
				from := path
				if name == "linked parent" {
					from = filepath.Dir(from)
				}
				to := filepath.Join(t.TempDir(), "target")
				if err := os.Rename(from, to); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(to, from); err != nil {
					t.Fatal(err)
				}
			case "deny":
				a.engine.SetRules([]permissions.Rule{denyRule("WriteFile(file.txt)")})
			case "ask":
				a.engine.SetRules([]permissions.Rule{askRule("EditFile(file.txt)")})
			case "tool":
				a.engine.SetRules([]permissions.Rule{denyRule("WriteFile")})
			}
			requireRemoteRewind(t, rig, ls, id, serverapi.RewindCodeAndConversation, -1)
			requireRewindContent(t, first, "after")
			requireRewindContent(t, path, "after")
			if len(a.ConversationHistory()) != 2 || len(a.RewindCheckpoints()) != 2 {
				t.Fatal("refusal changed history")
			}
		})
	}
}

// A session that works in piko's own settings folder doesn't open the user's settings to the web: no preview shows them,
// and a remote rewind doesn't bring back the higher ceiling they held.
func TestASessionInTheSettingsFolderKeepsThemFromTheWeb(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	code, err := settings.FilePath()
	require.NoError(t, err)
	require.True(t, fspath.Within(rig.home, code), "%s isn't in the test's home", code)
	const raised, lowered = `{"remoteControl":{"maxPermissionMode":"bypass-permissions"}}`, `{"remoteControl":{"maxPermissionMode":"accept-edits"}}`
	testhome.WriteFile(t, code, raised)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{
		Workspace: fspath.Canonicalize(filepath.Dir(code)), Model: "o:p/m", PermissionMode: "accept-edits", RemoteControl: new(true),
	}, false, false)
	require.NoError(t, err)
	name := filepath.Base(code)
	path := filepath.Join(ls.agent.cwd(), name)
	require.NoError(t, ls.agent.checkpoints.begin("lower it", "", 0, "", nil, 0))
	require.NoError(t, ls.agent.checkpoints.beforeWrite(path))
	testhome.WriteFile(t, path, lowered)
	ls.agent.checkpoints.end()

	status, body := remoteRequest(t, rig, http.MethodGet, "/v1/sessions/"+ls.currentId()+"/workspace-file?path="+name, nil)
	assert.Equal(t, http.StatusForbidden, status, "the preview answered %s", body)

	id := ls.agent.RewindCheckpoints()[0].ID
	files := previewRewind(t, rig, ls, id)
	assert.Equal(t, []serverapi.RewindSkippedFile{{Path: name, Reason: serverapi.RewindSkipProtected}}, files.Skipped)
	status, _, answer := acceptRewind(t, rig, ls, serverapi.RewindRequest{CheckpointId: id, Mode: serverapi.RewindCode, Revision: files.Revision})
	assert.Equal(t, http.StatusForbidden, status, "the rewind answered %s", answer)
	requireRewindContent(t, path, lowered)
}

func TestRemoteRewindConfinedToActiveWorktree(t *testing.T) {
	rig := newClientTestRigWithModel(t, "http://localhost:0")
	ls, repo, root := worktreeSession(t, rig.server, "accept-edits")
	path := filepath.Join(root, "work.txt")
	id := checkpointEdits(t, ls.agent, path)
	requireRemoteRewind(t, rig, ls, id, serverapi.RewindCode, 1)
	requireRewindContent(t, path, "work")
	main := filepath.Join(repo, "main.txt")
	id = checkpointEdits(t, ls.agent, main)
	if skipped := previewRewind(t, rig, ls, id).Skipped; !slices.Equal(skipped, []serverapi.RewindSkippedFile{{Path: main, Reason: serverapi.RewindSkipOtherCheckout}}) {
		t.Errorf("the preview skips %+v, want %s as a file of the checkout the session left", skipped, main)
	}
	requireRemoteRewind(t, rig, ls, id, serverapi.RewindCode, -1)
	requireRewindContent(t, main, "after")
	id = checkpointEdits(t, ls.agent, path)
	if _, err := ls.agent.exitWorktree(t.Context(), "keep", false); err != nil {
		t.Fatal(err)
	}
	requireRemoteRewind(t, rig, ls, id, serverapi.RewindCode, -1)
	requireRewindContent(t, path, "after")
}
