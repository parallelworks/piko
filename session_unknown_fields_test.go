package code

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// unknownHeaderFields are header fields a binary built with another backend writes and this one has no field for.
var unknownHeaderFields = map[string]string{
	"other_backend_account":    `"work"`,
	"other_backend_transcript": `{"path":"/tmp/t.jsonl","turns":[1,2]}`,
}

func writeSessionWithUnknownFields(t *testing.T, id string) {
	t.Helper()
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	var unknown strings.Builder
	for name, value := range unknownHeaderFields {
		fmt.Fprintf(&unknown, ",%q:%s", name, value)
	}
	lines := fmt.Sprintf(`{"type":"session","session":{"id":%q,"created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z","model":"me:test/model","workspace":%q,"permission_mode":"read-only"%s},"timestamp":"2026-01-02T03:04:05Z"}
{"type":"message","message":{"role":"user","content":"hello"},"timestamp":"2026-01-02T03:04:06Z"}
{"type":"message","message":{"role":"assistant","content":"answer"},"timestamp":"2026-01-02T03:04:07Z"}
`, id, t.TempDir(), unknown.String())
	require.NoError(t, os.WriteFile(path, []byte(lines), 0o600))
}

// headersOnDisk returns the session file's headers as written, oldest first.
func headersOnDisk(t *testing.T, id string) []json.RawMessage {
	t.Helper()
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var headers []json.RawMessage
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		var entry struct {
			Type    string          `json:"type"`
			Session json.RawMessage `json:"session"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.Type == "session" {
			headers = append(headers, entry.Session)
		}
	}
	return headers
}

// requireUnknownFieldsKept checks that step wrote a header after the written ones and that it kept every unknown field.
func requireUnknownFieldsKept(t *testing.T, id, step string, written int) int {
	t.Helper()
	headers := headersOnDisk(t, id)
	require.Greater(t, len(headers), written, "%s wrote no header", step)
	var last map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(headers[len(headers)-1], &last))
	for name, value := range unknownHeaderFields {
		got, ok := last[name]
		if !ok {
			t.Errorf("%s dropped %s from the header: %s", step, name, headers[len(headers)-1])
			continue
		}
		assert.JSONEq(t, value, string(got), "%s changed %s", step, name)
	}
	return len(headers)
}

func TestHeaderSavesKeepFieldsThisBinaryDoesNotKnow(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	writeSessionWithUnknownFields(t, id)

	require.NoError(t, RenameSession(id, "renamed offline"))
	written := requireUnknownFieldsKept(t, id, "a rename of a session nothing has open", 1)

	a := usageTestAgent(t, id, http.HandlerFunc(usageTestResponse))
	require.NoError(t, a.saveHeader())
	written = requireUnknownFieldsKept(t, id, "a save that reads the header from disk", written)

	resumeUsageTestAgent(t, a, id)
	model := "me:test/other"
	for _, step := range []struct {
		name string
		save func() error
	}{
		{"a turn", func() error { _, err := a.RunTurn(t.Context(), "hello again"); return err }},
		{"a rename of the open session", func() error { return a.RenameSession("renamed") }},
		{"a model change", func() error {
			a.applyTurnSettings(serverapi.SessionSettingsPatch{Model: &model})
			return nil
		}},
		{"a goal", func() error {
			a.updateSessionHeader(func(s *Session) { s.Goal = &SessionGoal{Condition: "finish", State: "active"} })
			return nil
		}},
		{"a scheduled task", func() error {
			return a.setSessionCrons([]SessionCron{{ID: "c1", Expression: "0 9 * * *", Prompt: "check", CreatedAt: time.Now()}})
		}},
		{"the sync before a fork", a.syncHeader},
		{"an idle eviction", a.saveHeaderPreservingUpdatedAt},
	} {
		require.NoError(t, step.save(), step.name)
		written = requireUnknownFieldsKept(t, id, step.name, written)
	}
}

func TestForkedSubagentHeadersKeepFieldsThisBinaryDoesNotKnow(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	writeSessionWithUnknownFields(t, id)
	writeSessionWithUnknownFields(t, SubagentSessionId(id, "task-1"))

	fork, err := forkSavedSession(id, "")
	require.NoError(t, err)
	requireUnknownFieldsKept(t, SubagentSessionId(fork.Id, "task-1"), "a fork's copy of a subagent", 1)
}

// encoding/json fills a field from a header member named in another case, so a save writes the field under its own
// name alone: a stale member kept beside it would win the next read.
func TestHeaderSaveWritesAFieldUnderItsOwnNameAlone(t *testing.T) {
	setTestHome(t)
	id := NewSessionId()
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	header := fmt.Sprintf(`{"type":"session","session":{"id":%q,"Name":"stale","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z","model":"me:test/model","workspace":"/w"},"timestamp":"2026-01-02T03:04:05Z"}`+"\n", id)
	require.NoError(t, os.WriteFile(path, []byte(header), 0o600))

	require.NoError(t, RenameSession(id, "renamed"))
	headers := headersOnDisk(t, id)
	require.Len(t, headers, 2)
	var last map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(headers[1], &last))
	assert.NotContains(t, last, "Name", "the save kept the stale member: %s", headers[1])
	assert.JSONEq(t, `"renamed"`, string(last["name"]))
	session, _, _, err := LoadSession(id)
	require.NoError(t, err)
	assert.Equal(t, "renamed", session.Name)
}

// The line is what pw wrote before it kept fields it doesn't know: a header holding none is written as it always was.
func TestHeaderWithOnlyKnownFieldsIsWrittenAsBefore(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	session := &Session{
		UsageVersion: 1, Id: "s1", Name: "name", AutoName: "auto", CreatedAt: at, UpdatedAt: at, Model: "claude:opus",
		ClaudeAccount: "work", ClaudeTranscriptPath: "/t.jsonl", ClaudeSessionID: "c1", ClaudeHistoryDigest: "d", Workspace: "/w",
		NoTools: true, Notebook: &serverapi.NotebookPairing{Path: "/n.ipynb"}, MainAgent: "main", AgentsJSON: "{}",
		Worktree: &SessionWorktree{Root: "/r", Dir: "/r/d", Branch: "b"}, PermissionMode: "auto", Effort: "high", Allocation: "a",
		RemoteControl: true, PlanPath: "/p.md", Owner: "user:x@y", Description: "task", AgentType: "explore", Depth: 1,
		HookIsolation: true, Dismissed: true, Goal: &SessionGoal{Condition: "c", State: "active"},
		Crons: []SessionCron{{ID: "c1", Expression: "0 9 * * *", Prompt: "p", CreatedAt: at, Next: at}},
	}
	const want = `{"type":"session","session":{"usage_version":1,"id":"s1","name":"name","auto_name":"auto","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z","model":"claude:opus","claude_account":"work","claude_transcript_path":"/t.jsonl","claude_session_id":"c1","claude_history_digest":"d","workspace":"/w","no_tools":true,"notebook":{"path":"/n.ipynb"},"main_agent":"main","agents_json":"{}","worktree":{"root":"/r","dir":"/r/d","branch":"b"},"permission_mode":"auto","effort":"high","allocation":"a","remote_control":true,"plan_path":"/p.md","owner":"user:x@y","description":"task","agent_type":"explore","depth":1,"hook_isolation":true,"dismissed":true,"goal":{"condition":"c","state":"active"},"crons":[{"id":"c1","expression":"0 9 * * *","prompt":"p","recurring":false,"created_at":"2026-01-02T03:04:05Z","next":"2026-01-02T03:04:05Z"}]},"timestamp":"2026-01-02T03:04:05Z"}`
	line, err := json.Marshal(SessionMessage{Type: "session", Session: session, Timestamp: at})
	require.NoError(t, err)
	if string(line) != want {
		t.Errorf("header =\n%s\nwant\n%s", line, want)
	}

	var read SessionMessage
	require.NoError(t, json.Unmarshal(line, &read))
	again, err := json.Marshal(read)
	require.NoError(t, err)
	if string(again) != want {
		t.Errorf("header read and written again =\n%s\nwant\n%s", again, want)
	}
}
