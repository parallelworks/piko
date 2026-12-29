package piko

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

func historyTexts(t *testing.T, s *appServer, id string) []string {
	t.Helper()
	detail, err := s.sessionDetail(id)
	require.NoError(t, err)
	var texts []string
	for _, item := range detail.History {
		texts = append(texts, item.Text)
	}
	return texts
}

// rewriteKeepingStamp puts other words in a session's file without moving its size or mtime.
func rewriteKeepingStamp(t *testing.T, id, old, replacement string) os.FileInfo {
	t.Helper()
	require.Len(t, replacement, len(old))
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, bytes.Replace(data, []byte(old), []byte(replacement), 1), 0o600))
	require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
	return info
}

// A session nobody hosts is read each time it is opened, and has not changed since: its file is
// parsed again only once its size or mtime has moved.
func TestASavedTranscriptIsParsedOncePerChangeOfItsFile(t *testing.T) {
	setTestHome(t)
	const id = "20240101-000000-aaaa"
	seedSession(t, id, "first prompt")
	s := &appServer{}
	require.Equal(t, []string{"first prompt"}, historyTexts(t, s, id))

	rewriteKeepingStamp(t, id, "first prompt", "other prompt")
	require.Equal(t, []string{"first prompt"}, historyTexts(t, s, id), "a file with the size and mtime it had was parsed again")

	path, err := sessionFilePath(id)
	require.NoError(t, err)
	written, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "an answer"}, ""))
	// A file system can stamp two writes with one time, and then only the size tells them apart.
	require.NoError(t, os.Chtimes(path, written.ModTime(), written.ModTime()))
	require.Equal(t, []string{"other prompt", "an answer"}, historyTexts(t, s, id), "a file that grew")

	info := rewriteKeepingStamp(t, id, "other prompt", "third prompt")
	moved := info.ModTime().Add(time.Hour)
	require.NoError(t, os.Chtimes(path, moved, moved))
	require.Equal(t, []string{"third prompt", "an answer"}, historyTexts(t, s, id), "a file of the same size written since")

	// A reader that wants no history is not given the one kept.
	detail, err := s.sessionDetailWith(id, false)
	require.NoError(t, err)
	require.Empty(t, detail.History)
	require.Equal(t, 1, detail.Messages)
}

// What a transcript shows that its session's file does not hold is read at every read: the file
// kept in memory names a plan and an edit, not what the plan says or where the edit lands now.
func TestASavedTranscriptShowsWhatOtherFilesHoldNow(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	source := filepath.Join(workspace, "a.go")
	require.NoError(t, os.WriteFile(source, []byte("package a\n\nconst x = 2\n"), 0o600))
	plans, err := statedirs.Plans()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(plans, 0o700))
	plan := filepath.Join(plans, "plan.md")
	require.NoError(t, os.WriteFile(plan, []byte("first plan"), 0o600))

	const id = "20240101-000000-bbbb"
	require.NoError(t, SaveSession(&Session{Id: id, Model: "m", Workspace: workspace, CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	require.NoError(t, AppendMessagesBulk(id, []parallelworks.ChatMessage{
		{Role: "user", Content: "<command-input>/plan</command-input>\n<command-stdout>" + plan + "</command-stdout>"},
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new("call_1"), Function: parallelworks.FunctionCall{
			Name: "EditFile", Arguments: `{"path":"a.go","old_string":"const x = 1","new_string":"const x = 2"}`,
		}}}},
		{Role: "tool", ToolCallID: new("call_1"), Content: "ok"},
	}))
	s := &appServer{}
	read := func() (detail *serverapi.SessionDetail, planned, edit serverapi.HistoryItem) {
		t.Helper()
		detail, err := s.sessionDetail(id)
		require.NoError(t, err)
		require.Len(t, detail.History, 3)
		require.Equal(t, "plan_view", detail.History[0].Kind)
		require.Equal(t, "tool_call", detail.History[1].Kind)
		return detail, detail.History[0], detail.History[1]
	}

	first, planned, edit := read()
	require.Equal(t, "first plan", planned.PlanBody)
	require.Equal(t, 3, edit.StartLine)
	require.Nil(t, first.PinnedAt)

	require.NoError(t, os.WriteFile(plan, []byte("second plan"), 0o600))
	require.NoError(t, os.WriteFile(source, []byte("package a\n\n\nconst x = 2\n"), 0o600))
	require.NoError(t, pinSessionView(id, true))
	second, planned, edit := read()
	require.Equal(t, "second plan", planned.PlanBody)
	require.Equal(t, 4, edit.StartLine)
	require.NotNil(t, second.PinnedAt)
}

// A reader that leaves previews to their refs takes them out of the history it is given, which is not the one kept.
func TestASavedTranscriptKeepsThePreviewsAReaderLeavesToTheirRefs(t *testing.T) {
	setTestHome(t)
	var shot bytes.Buffer
	require.NoError(t, png.Encode(&shot, image.NewRGBA(image.Rect(0, 0, 8, 8))))
	const id = "20240101-000000-dddd"
	require.NoError(t, SaveSession(&Session{Id: id, Model: "m", Workspace: "/w", CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: []chatcontent.Part{
		{Type: "text", Text: "look"},
		{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(shot.Bytes())}},
	}}, ""))
	s := &appServer{}
	preview := func(byRef bool) []byte {
		t.Helper()
		detail, err := s.sessionDetail(id)
		require.NoError(t, err)
		if byRef {
			s.leavePreviewsToRefs(id, detail.History)
		}
		require.Len(t, detail.History, 1)
		require.Len(t, detail.History[0].Images, 1)
		return detail.History[0].Images[0].Data
	}
	require.Empty(t, preview(true))
	require.NotEmpty(t, preview(false), "the first reader's history was the one kept")
	require.Empty(t, preview(true))
	require.NotEmpty(t, preview(false), "a later reader was given the history kept")
}

// Each reader numbers the edits in the history it is given, so no two are given the same one.
func TestASavedTranscriptIsReadByManyAtOnce(t *testing.T) {
	setTestHome(t)
	workspace := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "a.go"), []byte("package a\n\nconst x = 2\n"), 0o600))
	const id = "20240101-000000-cccc"
	require.NoError(t, SaveSession(&Session{Id: id, Model: "m", Workspace: workspace, CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	require.NoError(t, AppendMessagesBulk(id, []parallelworks.ChatMessage{
		{Role: "assistant", ToolCalls: []parallelworks.ToolCall{{ID: new("call_1"), Function: parallelworks.FunctionCall{
			Name: "EditFile", Arguments: `{"path":"a.go","old_string":"const x = 1","new_string":"const x = 2"}`,
		}}}},
		{Role: "tool", ToolCallID: new("call_1"), Content: "ok"},
	}))
	s := &appServer{}
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for range 20 {
				detail, err := s.sessionDetail(id)
				if err != nil || len(detail.History) != 2 || detail.History[0].StartLine != 3 {
					t.Errorf("read %+v, %v", detail, err)
					return
				}
			}
		})
	}
	readers.Wait()
}

func TestSavedTranscriptsKeptAreBoundedByTheirFiles(t *testing.T) {
	dir := t.TempDir()
	file := func(name string, size int64) (string, os.FileInfo) {
		t.Helper()
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, nil, 0o600))
		require.NoError(t, os.Truncate(path, size))
		info, err := os.Stat(path)
		require.NoError(t, err)
		return path, info
	}
	var kept keptReads[savedTranscript]
	has := func(path string, info os.FileInfo) bool {
		_, ok := kept.find(path, info)
		return ok
	}
	const most = maxKeptReadBytes * 5 / 8
	a, aInfo := file("a", most)
	b, bInfo := file("b", most)
	kept.keep(a, aInfo, savedTranscript{})
	kept.keep(b, bInfo, savedTranscript{})
	require.False(t, has(a, aInfo), "the oldest is let go for one that does not fit beside it")
	require.True(t, has(b, bInfo))

	c, cInfo := file("c", maxKeptReadBytes+1)
	kept.keep(c, cInfo, savedTranscript{})
	require.False(t, has(c, cInfo), "one larger than the bound is not kept")
	require.True(t, has(b, bInfo))

	// A file read again is counted once.
	kept.keep(b, bInfo, savedTranscript{})
	d, dInfo := file("d", maxKeptReadBytes-most)
	kept.keep(d, dInfo, savedTranscript{})
	require.True(t, has(b, bInfo))
	require.True(t, has(d, dInfo))

	// One read again is the newest kept, so it is not the one let go next.
	kept.keep(b, bInfo, savedTranscript{})
	e, eInfo := file("e", maxKeptReadBytes-most)
	kept.keep(e, eInfo, savedTranscript{})
	require.True(t, has(b, bInfo))
	require.False(t, has(d, dInfo))
	require.True(t, has(e, eInfo))
}
