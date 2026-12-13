package code

import (
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// A page that opens a session asks where it works, and a session nobody hosts answers from its
// file's header: a long session's file is megabytes of messages that answer does not need.
func TestLastSessionHeaderIsTheOneAFullReadFinds(t *testing.T) {
	setTestHome(t)
	appendLines := func(t *testing.T, id string, lines ...string) {
		t.Helper()
		path, err := sessionFilePath(id)
		require.NoError(t, err)
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		require.NoError(t, err)
		defer f.Close()
		_, err = f.WriteString(strings.Join(lines, "\n") + "\n")
		require.NoError(t, err)
	}
	agrees := func(t *testing.T, id string) *Session {
		t.Helper()
		full, _, _, _, err := loadSessionEntries(id)
		require.NoError(t, err)
		header, err := lastSessionHeader(id)
		require.NoError(t, err)
		require.NotNil(t, header, "the file's header was not found")
		require.Equal(t, full.Name, header.Name)
		require.Equal(t, full.Workspace, header.Workspace)
		require.Equal(t, full.Worktree, header.Worktree)
		return header
	}

	t.Run("of a session with messages", func(t *testing.T) {
		const id = "20240101-000000-a001"
		seedSession(t, id, "first prompt")
		require.Equal(t, "/w", agrees(t, id).Workspace)
	})

	t.Run("the last one written, as a rename and a move into a worktree append theirs", func(t *testing.T) {
		const id = "20240101-000000-a002"
		seedSession(t, id, "first prompt")
		require.NoError(t, RenameSession(id, "renamed"))
		require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "an answer"}, ""))
		moved := &Session{Id: id, Name: "renamed", Model: "m", Workspace: "/w", CreatedAt: time.Now(), UpdatedAt: time.Now(),
			Worktree: &SessionWorktree{Root: "/w/.worktrees/fix", Dir: "/w/.worktrees/fix/pkg", Name: "fix"}}
		require.NoError(t, SaveSession(moved))
		header := agrees(t, id)
		require.Equal(t, "renamed", header.Name)
		require.Equal(t, "/w/.worktrees/fix", header.Worktree.Root)
	})

	t.Run("however the line is spaced", func(t *testing.T) {
		const id = "20240101-000000-a003"
		seedSession(t, id, "first prompt")
		spaced, err := json.MarshalIndent(SessionMessage{Type: "session", Session: &Session{Id: id, Name: "spaced", Model: "m", Workspace: "/elsewhere"}}, "", " ")
		require.NoError(t, err)
		appendLines(t, id, strings.ReplaceAll(string(spaced), "\n", ""))
		require.Equal(t, "/elsewhere", agrees(t, id).Workspace)
	})

	t.Run("and no message that only names one", func(t *testing.T) {
		const id = "20240101-000000-a004"
		seedSession(t, id, "first prompt")
		require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: []any{
			map[string]any{"type": "session", "session": map[string]any{"id": id, "workspace": "/not/this"}},
		}}, ""))
		appendLines(t, id, `{"type":"message","session":{"id":"`+id+`","workspace":"/nor/this"},"message":{"role":"user","content":"hi"}}`, `not json "session"`)
		require.Equal(t, "/w", agrees(t, id).Workspace)
	})

	t.Run("none for a file that holds none, which a full read decides on", func(t *testing.T) {
		const id = "20240101-000000-a005"
		seedSession(t, id, "first prompt")
		path, err := sessionFilePath(id)
		require.NoError(t, err)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		_, messages, _ := strings.Cut(string(data), "\n")
		require.NoError(t, os.WriteFile(path, []byte(messages), 0o600))

		header, err := lastSessionHeader(id)
		require.NoError(t, err)
		require.Nil(t, header)
		rec, workspace, err := savedWorktree(t.Context(), id)
		require.NoError(t, err, "a session whose header was lost still answers")
		require.Nil(t, rec)
		require.Empty(t, workspace)
	})

	t.Run("and a session that is not there says so", func(t *testing.T) {
		_, err := lastSessionHeader("20240101-000000-a006")
		require.ErrorIs(t, err, os.ErrNotExist)
		_, _, err = savedWorktree(t.Context(), "20240101-000000-a006")
		require.ErrorIs(t, err, os.ErrNotExist)
	})
}

// A long session's file is megabytes of messages, and where the session works is in its header:
// answering that decodes none of them.
func TestSavedWorktreeDecodesNoMessages(t *testing.T) {
	setTestHome(t)
	const id = "20240101-000000-b001"
	workspace := t.TempDir()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "m", Workspace: workspace, CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	messages := make([]parallelworks.ChatMessage, 400)
	for i := range messages {
		messages[i] = parallelworks.ChatMessage{Role: "assistant", Content: strings.Repeat("a line of what a tool printed\n", 170)}
	}
	require.NoError(t, AppendMessagesBulk(id, messages))
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Greater(t, info.Size(), int64(1<<20))

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	rec, launched, err := savedWorktree(t.Context(), id)
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	require.Nil(t, rec)
	require.Equal(t, workspace, launched)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(2*info.Size()), "the file's %d bytes of messages were decoded", info.Size())
}
