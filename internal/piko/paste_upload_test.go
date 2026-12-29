package piko

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/permissions"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Uploads past huma's 1MB default body cap must reach the handler; a 404 for
// the unknown session proves they did rather than being refused with a 413.
func TestAttachmentUploadsAcceptBodiesOverOneMegabyte(t *testing.T) {
	setTestHome(t)
	_, api := humatest.New(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	s.registerControlRoutes(api)

	big := []byte(strings.Repeat("x", 3<<20))
	for route, body := range map[string]map[string]any{
		"texts":  {"data": big},
		"images": {"seq": 1, "data": big},
	} {
		resp := api.Post("/v1/sessions/20260924-120000-aaaa/"+route, body)
		if resp.Code != http.StatusNotFound {
			t.Fatalf("3MiB %s upload = %d %s, want 404 for the unknown session", route, resp.Code, resp.Body.String())
		}
	}
}

func saveAttachments(t *testing.T, id string) (paste, image string) {
	t.Helper()
	a := &Agent{sessionId: id, approvedReadDirs: newApprovedDirectories(nil)}
	saved, err := a.SaveTextAttachment("pasted")
	require.NoError(t, err)
	image, err = a.SaveImageAttachment(1, []byte("png"), "image/png")
	require.NoError(t, err)
	return saved.Path, image
}

func TestDeletingASessionRemovesItsAttachments(t *testing.T) {
	setTestHome(t)
	gone, kept := "20260928-120000-aaaa", "20260928-120000-bbbb"
	seedSession(t, gone, "first")
	seedSession(t, kept, "second")
	gonePaste, goneImage := saveAttachments(t, gone)
	keptPaste, keptImage := saveAttachments(t, kept)

	require.NoError(t, deleteSession(gone))

	for _, path := range []string{gonePaste, goneImage} {
		_, err := os.Stat(filepath.Dir(path))
		require.ErrorIs(t, err, fs.ErrNotExist, "attachment dir survived its session: %s", path)
	}
	for _, path := range []string{keptPaste, keptImage} {
		_, err := os.Stat(path)
		require.NoError(t, err, "another session's attachment was removed")
	}
}

func TestRetentionSweepRemovesExpiredSessionAttachments(t *testing.T) {
	setTestHome(t)
	old := "20260101-000000-aaaa"
	seedSession(t, old, "old")
	paste, _ := saveAttachments(t, old)
	dir, err := SessionDir()
	require.NoError(t, err)
	stale := time.Now().AddDate(0, 0, -40)
	require.NoError(t, os.Chtimes(filepath.Join(dir, old+".jsonl"), stale, stale))

	CleanupOldSessions(30, "")

	_, err = os.Stat(filepath.Dir(paste))
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestUnsavedAttachmentsAgeOut(t *testing.T) {
	setTestHome(t)
	paste, image := saveAttachments(t, "")
	stale := time.Now().Add(-2 * unsavedAttachmentsStaleAfter)
	require.NoError(t, os.Chtimes(filepath.Dir(paste), stale, stale))

	CleanupOldSessions(0, "")

	_, err := os.Stat(filepath.Dir(paste))
	require.ErrorIs(t, err, fs.ErrNotExist, "stale unsaved pastes survived")
	_, err = os.Stat(image)
	require.NoError(t, err, "fresh unsaved images were removed")
}

// A saved paste or image stays readable without a prompt by its resumed session, and only by it.
func TestResumedSessionCanReadItsSavedAttachments(t *testing.T) {
	setTestHome(t)
	session := &Session{Id: NewSessionId(), CreatedAt: time.Now()}
	paste, image := saveAttachments(t, session.Id)

	for _, path := range []string{paste, image} {
		a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
		assert.False(t, a.ownsSessionFile(path), "a fresh agent already trusts another session's %s", path)
		a.ResumeLoadedSession(t.Context(), session, []parallelworks.ChatMessage{{Role: "user", Content: "hi"}}, nil)
		assert.True(t, a.ownsSessionFile(path), "resumed session cannot read its own %s without a prompt", path)

		started := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, SessionId: session.Id})
		assert.True(t, started.ownsSessionFile(path), "agent started on the session cannot read its %s without a prompt", path)
	}
}

func TestRemoveSessionAttachmentsRefusesDotIds(t *testing.T) {
	setTestHome(t)
	paste, _ := saveAttachments(t, "20260928-120000-aaaa")
	for _, id := range []string{"", ".", ".."} {
		require.NoError(t, removeSessionAttachments(id))
	}
	_, err := os.Stat(paste)
	require.NoError(t, err, "a dot id removed the attachment cache")
}

// The saved paste is readable without a prompt from a remote origin too: a web
// turn must read the paste its own composer uploaded.
func TestSavedPasteIsPrivateAndReadableWithoutPrompt(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId(), approvedReadDirs: newApprovedDirectories(nil)}
	content := strings.Repeat("pasted line\n", 20000)

	saved, err := a.SaveTextAttachment(content)
	require.NoError(t, err)
	path := saved.Path
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, content, string(data))

	engine := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	engine.SetRemoteTurn(true)
	access := &workspaceAccess{
		engine: engine,
		confirm: func(_ context.Context, _, command, reason string) approval.Answer {
			t.Fatalf("reading the saved paste asked for approval: %s", command)
			return approval.Answer{}
		},
		read:         newApprovedDirectories(nil),
		write:        newApprovedDirectories(nil),
		sessionFiles: a.ownsSessionFile,
	}
	workspace := t.TempDir()

	args, _ := json.Marshal(map[string]any{"path": path, "limit": 2})
	out, err := (&ReadFileTool{workspace: workspace, access: access}).Execute(t.Context(), args)
	require.NoError(t, err)
	assert.Contains(t, out, "pasted line")

	args, _ = json.Marshal(map[string]any{"pattern": "pasted", "path": path, "output_mode": "count"})
	out, err = (&GrepTool{workspace: workspace, access: access}).Execute(t.Context(), args)
	require.NoError(t, err)
	assert.Contains(t, out, "20000")
}
