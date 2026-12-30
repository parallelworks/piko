package piko

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pointerMessage saves a paste for a and returns the user message that sent it as a pointer to its file.
func pointerMessage(t *testing.T, a *Agent, typedBefore, content string) (parallelworks.ChatMessage, string) {
	t.Helper()
	saved, err := a.SaveTextAttachment(content)
	require.NoError(t, err)
	typed := typedBefore + saved.Placeholder
	pastes, err := a.sessionPastes([]serverapi.PasteRef{{Placeholder: saved.Placeholder, Id: saved.Id, Session: saved.Session}}, typed, false)
	require.NoError(t, err)
	expanded, records := expandPastes(typed, []resolvedPaste{{sessionPaste: pastes[0], lines: saved.Lines, bytes: saved.Bytes}})
	msg := parallelworks.ChatMessage{Role: "user", Content: expanded}
	markPasteRecords(&msg, records)
	return msg, typed
}

func TestBranchKeepsOnlyReferencedAttachments(t *testing.T) {
	setTestHome(t)
	s := newAppServer(t.Context(), parallelworks.NewClient("http://localhost:0"), "test")
	defer s.shutdownAll("test")
	id := NewSessionId()
	a := &Agent{sessionId: id}
	require.NoError(t, SaveSession(&Session{Id: id, Model: "m", Workspace: t.TempDir(), CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	path, err := a.SaveImageAttachment(1, encodedPNG(t, 5, 5), "image/png")
	require.NoError(t, err)
	first, _ := pointerMessage(t, a, "read "+path+" ", "kept")
	draft, _ := pointerMessage(t, a, "edit ", "draft")
	later, _ := pointerMessage(t, a, "later ", "unrelated")
	require.NoError(t, AppendMessagesBulk(id, []parallelworks.ChatMessage{first, draft, later}))
	_, err = a.SaveImageAttachment(2, encodedPNG(t, 3, 3), "image/png")
	require.NoError(t, err)
	_, err = a.SaveTextAttachment("unsent")
	require.NoError(t, err)
	fork, err := s.branchSession(id, serverapi.BranchRequest{HistoryIndex: 1, Kind: "user", ExpectedTotal: 3, HistoryRevision: branchRevision(t, s, id)}, false)
	require.NoError(t, err)
	latest, err := s.fork(t.Context(), id, serverapi.ForkRequest{RequireIdle: true}, false)
	require.NoError(t, err)
	latestDir, err := appdirs.CachePath("code-pastes", latest.Id)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(latestDir, "paste-3.txt"))
	assert.NoFileExists(t, filepath.Join(latestDir, "paste-4.txt"))
	for cache, want := range map[string][]string{"code-pastes": {"paste-1.txt", "paste-2.txt"}, "code-images": {"image-1.png"}} {
		dir, err := appdirs.CachePath(cache, fork.Id)
		require.NoError(t, err)
		files, err := os.ReadDir(dir)
		require.NoError(t, err)
		var got []string
		for _, file := range files {
			got = append(got, file.Name())
		}
		assert.Equal(t, want, got)
	}
}

// A fork's pastes need no approval, outlive the parent, and number on from the copied ones.
func TestForkKeepsItsPastes(t *testing.T) {
	setTestHome(t)
	parent := &Agent{sessionId: NewSessionId(), approvedReadDirs: newApprovedDirectories(nil)}
	require.NoError(t, SaveSession(&Session{Id: parent.sessionId, Model: "m", Workspace: "/w", CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	content := numberedPaste(400)
	msg, typed := pointerMessage(t, parent, "read ", content)
	require.NoError(t, AppendMessageAs(parent.sessionId, msg, ""))

	forked, err := forkSavedSession(parent.sessionId, "")
	require.NoError(t, err)
	forkId := forked.Id
	forkPaste, err := appdirs.CachePath("code-pastes", forkId, "paste-1.txt")
	require.NoError(t, err)
	parentPaste, err := appdirs.CachePath("code-pastes", parent.sessionId, "paste-1.txt")
	require.NoError(t, err)
	linked, err := os.Stat(forkPaste)
	require.NoError(t, err)
	original, err := os.Stat(parentPaste)
	require.NoError(t, err)
	assert.True(t, os.SameFile(original, linked), "the fork copied a paste it could share")
	require.NoError(t, deleteSession(parent.sessionId))

	_, msgs, _, err := LoadSession(forkId)
	require.NoError(t, err)
	users := userItems(messagesToHistory(msgs, nil))
	require.Len(t, users, 1)
	assert.Equal(t, typed, users[0].Text)
	assert.Contains(t, promptText(msgs[0]), forkPaste)
	assert.NotContains(t, promptText(msgs[0]), parent.sessionId)

	fork := &Agent{sessionId: forkId, approvedReadDirs: newApprovedDirectories(nil)}
	assert.True(t, fork.ownsSessionFile(forkPaste))
	data, err := os.ReadFile(forkPaste)
	require.NoError(t, err)
	assert.Equal(t, content, string(data))
	next, err := fork.SaveTextAttachment("one more\n")
	require.NoError(t, err)
	assert.Equal(t, 2, next.Id)
}

// Ids of another length move the records after a rewritten pointer; inline text and the original stay.
func TestRebasePastesMovesRecordsWithTheirPointers(t *testing.T) {
	from, to := "/c/code-pastes/20240101-000000-9a9a", "/c/code-pastes/20261002-120000-0123abcd"
	pastes := []resolvedPaste{
		{placeholder: "[Pasted text #1 +2 lines]", id: 1, path: from + "/paste-1.txt", lines: 2, bytes: 4, inline: true, text: "see " + from + "/x\n"},
		{placeholder: "[Pasted text #2 +9 lines]", id: 2, path: from + "/paste-2.txt", lines: 9, bytes: 900},
		{placeholder: "[Pasted text #3 +9 lines]", id: 3, path: from + "/paste-3.txt", lines: 9, bytes: 900},
	}
	typed := "[Pasted text #1 +2 lines] then [Pasted text #2 +9 lines] and [Pasted text #3 +9 lines]"
	expanded, records := expandPastes(typed, pastes)
	msg := parallelworks.ChatMessage{Role: "user", Content: expanded}
	markPasteRecords(&msg, records)

	got, changed := rebasePastes(msg, from, to)
	require.True(t, changed)
	text := promptText(got)
	assert.Equal(t, typed, displayText(text, messagePasteRecords(got)))
	assert.Contains(t, text, to+"/paste-2.txt")
	assert.Contains(t, text, to+"/paste-3.txt")
	assert.Contains(t, text, "see "+from+"/x")
	assert.Equal(t, expanded, promptText(msg))
}

// The calls a fork's model replays name the fork's pastes, Windows paths included.
func TestForkedToolCallsNameTheForksPastes(t *testing.T) {
	from, to := `C:\Users\me\code-pastes\20240101-000000-9a9a`, `C:\Users\me\code-pastes\20261002-120000-0123abcd`
	args, err := json.Marshal(map[string]string{"path": filepath.Join(from, "paste-2.txt")})
	require.NoError(t, err)
	call := parallelworks.ChatMessage{
		Role:            "assistant",
		ToolCalls:       []parallelworks.ToolCall{{Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: string(args)}}},
		ResponsesOutput: []any{map[string]any{"type": "function_call", "name": "ReadFile", "arguments": string(args)}},
	}

	moved, changed := rebasePastes(call, from, to)
	require.True(t, changed)
	var got map[string]string
	require.NoError(t, json.Unmarshal([]byte(moved.ToolCalls[0].Function.Arguments), &got))
	assert.Equal(t, filepath.Join(to, "paste-2.txt"), got["path"])
	assert.Nil(t, moved.ResponsesOutput, "the fork would replay the parent's paths")
	assert.Equal(t, string(args), call.ToolCalls[0].Function.Arguments)
}

// A child's copied transcript points at the fork's pastes too.
func TestForkPointsChildTranscriptsAtItsPastes(t *testing.T) {
	setTestHome(t)
	parent := &Agent{sessionId: NewSessionId(), approvedReadDirs: newApprovedDirectories(nil)}
	require.NoError(t, SaveSession(&Session{Id: parent.sessionId, Model: "m", Workspace: "/w", CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	require.NoError(t, AppendMessageAs(parent.sessionId, parallelworks.ChatMessage{Role: "user", Content: "delegate"}, ""))
	childId := SubagentSessionId(parent.sessionId, "task-1")
	require.NoError(t, SaveSession(&Session{Id: childId, Model: "m", Workspace: "/w", CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	msg, typed := pointerMessage(t, parent, "also read ", numberedPaste(400))
	require.NoError(t, AppendMessageAs(childId, msg, ""))

	forked, err := forkSavedSession(parent.sessionId, "")
	require.NoError(t, err)
	forkId := forked.Id

	_, msgs, _, err := LoadSession(SubagentSessionId(forkId, "task-1"))
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	forkPaste, err := appdirs.CachePath("code-pastes", forkId, "paste-1.txt")
	require.NoError(t, err)
	assert.Contains(t, promptText(msgs[0]), forkPaste)
	assert.Equal(t, typed, displayText(promptText(msgs[0]), messagePasteRecords(msgs[0])))
}

// A skill run on a paste still matches its activation record in the fork, so a resume keeps it active.
func TestForkedSkillWithAPasteStaysActive(t *testing.T) {
	setTestHome(t)
	parent := &Agent{sessionId: NewSessionId(), approvedReadDirs: newApprovedDirectories(nil)}
	require.NoError(t, SaveSession(&Session{Id: parent.sessionId, Model: "m", Workspace: "/w", CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	msg, _ := pointerMessage(t, parent, "review ", numberedPaste(400))
	rec := skilldef.Activation{Name: "review", Prompt: promptText(msg), Marker: "m1"}
	msg.Content = skillActivationEnvelope(rec)
	markSkillActivationMessage(&msg, rec.Marker)
	require.NoError(t, AppendMessageAs(parent.sessionId, msg, ""))
	appendSkillActivation(parent.sessionId, rec)

	forked, err := forkSavedSession(parent.sessionId, "")
	require.NoError(t, err)
	_, msgs, activations, err := LoadSession(forked.Id)
	require.NoError(t, err)
	require.Len(t, activations, 1)
	assert.NotContains(t, activations[0].Prompt, parent.sessionId)
	assert.True(t, messageHasSkillActivation(msgs[0], activations[0]), "the record no longer matches its message")
}

// A paste in /fork's prompt reaches the copy's model as the paste the copy already holds.
func TestForkPromptSendsItsPaste(t *testing.T) {
	rig := newPasteRig(t)
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	saved, err := runner.SaveTextAttachment(numberedPaste(200))
	require.NoError(t, err)

	res, err := runner.ForkSession("summarize "+saved.Placeholder, refsTo(saved))
	require.NoError(t, err)
	testwait.Within(t, 15*time.Second, "the copy's turn to finish", func() bool {
		_, msgs, _, err := LoadSession(res.Id)
		return err == nil && len(msgs) == 2
	})
	assert.Contains(t, rig.lastBody(t), "pasted line 00200", "the copy's model did not get the paste")
	dir, err := appdirs.CachePath("code-pastes", res.Id)
	require.NoError(t, err)
	copies, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, copies, 1, "the copy saved the paste it already held again")
}
