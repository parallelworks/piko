package code

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSessionDirIsPrivate(t *testing.T) {
	setTestHome(t)

	dir, err := SessionDir()
	require.NoError(t, err)

	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())

	state, err := appdirs.StateDir()
	require.NoError(t, err)
	stateInfo, err := os.Stat(state)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), stateInfo.Mode().Perm())
}

func TestSessionDirTightensWorldReadableDirs(t *testing.T) {
	home := setTestHome(t)
	dir := filepath.Join(home, ".local", "state", "pw", "code-sessions")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.Chmod(dir, 0o755))
	require.NoError(t, os.Chmod(filepath.Dir(dir), 0o755))

	got, err := SessionDir()
	require.NoError(t, err)
	require.Equal(t, dir, got)

	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	parent, err := os.Stat(filepath.Dir(dir))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), parent.Mode().Perm())
}

func TestSessionTranscriptIsPrivate(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "test", UpdatedAt: time.Now()}))

	path, err := sessionFilePath(id)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	require.NoError(t, SaveSession(&Session{Id: id, Model: "test-2", UpdatedAt: time.Now()}))
	info, err = os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestSessionTranscriptTightensWorldReadableFile(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	require.NoError(t, appdirs.EnsureParent(path))
	require.NoError(t, os.WriteFile(path, nil, 0o644))
	require.NoError(t, os.Chmod(path, 0o644))

	require.NoError(t, SaveSession(&Session{Id: id, Model: "test", UpdatedAt: time.Now()}))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestSubagentTranscriptIsPrivate(t *testing.T) {
	setTestHome(t)
	id := SubagentSessionId(NewSessionId(), "task-1")
	require.NoError(t, SaveSession(&Session{Id: id, Model: "test", UpdatedAt: time.Now()}))

	path, err := sessionFilePath(id)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	dirInfo, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())
}

func TestInputHistoryIsPrivate(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	require.NoError(t, AppendInputHistory(ws, tui.InputEntry{Text: "first prompt"}))

	path, err := historyFilePath(ws)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	dirInfo, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	require.NoError(t, AppendInputHistory(ws, tui.InputEntry{Text: "second prompt"}))
	info, err = os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestInputHistoryTightensWorldReadableFile(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	path, err := historyFilePath(ws)
	require.NoError(t, err)
	require.NoError(t, appdirs.EnsureParent(path))
	require.NoError(t, os.WriteFile(path, []byte("\"old prompt\"\n"), 0o644))
	require.NoError(t, os.Chmod(path, 0o644))

	require.NoError(t, AppendInputHistory(ws, tui.InputEntry{Text: "new prompt"}))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestRewriteHistoryStaysPrivateOverStaleTmpFile(t *testing.T) {
	setTestHome(t)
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
	assert.Equal(t, []tui.InputEntry{{Text: "kept prompt"}}, LoadInputHistory(ws))
}

func TestSessionTranscriptAppendPersistsWithoutRechmod(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	require.NoError(t, appdirs.EnsureParent(path))
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	require.NoError(t, os.Chmod(path, 0o600))

	require.NoError(t, SaveSession(&Session{Id: id, Model: "already-private", UpdatedAt: time.Now()}))

	session, _, _, err := LoadSession(id)
	require.NoError(t, err)
	require.NotNil(t, session)
	assert.Equal(t, "already-private", session.Model)

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestSaveImageAttachmentIsPrivate(t *testing.T) {
	setTestHome(t)
	a := &Agent{sessionId: NewSessionId()}

	path, err := a.SaveImageAttachment(1, []byte("fake png bytes"), "image/png")
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	dirInfo, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())
	cacheInfo, err := os.Stat(filepath.Dir(filepath.Dir(path)))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), cacheInfo.Mode().Perm())
}

func TestSaveImageAttachmentTightensWorldReadableArtifacts(t *testing.T) {
	home := setTestHome(t)
	session := NewSessionId()
	dir := filepath.Join(home, ".cache", "pw", "code-images", session)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.Chmod(dir, 0o755))
	require.NoError(t, os.Chmod(filepath.Dir(dir), 0o755))
	require.NoError(t, os.Chmod(filepath.Dir(filepath.Dir(dir)), 0o755))
	existing := filepath.Join(dir, "image-1.png")
	require.NoError(t, os.WriteFile(existing, []byte("old"), 0o644))
	require.NoError(t, os.Chmod(existing, 0o644))

	a := &Agent{sessionId: session}
	path, err := a.SaveImageAttachment(1, []byte("new"), "image/png")
	require.NoError(t, err)
	require.Equal(t, existing, path)

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	dirInfo, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())
	parentInfo, err := os.Stat(filepath.Dir(dir))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), parentInfo.Mode().Perm())
	baseInfo, err := os.Stat(filepath.Dir(filepath.Dir(dir)))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), baseInfo.Mode().Perm())
}
