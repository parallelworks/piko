package piko

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tinyPNG(t *testing.T, shade uint8) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for i := range img.Pix {
		img.Pix[i] = shade
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func jsonString(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// sessionWithEdits is a saved session whose turns edit a file in its workspace, run commands
// together, and show pictures.
func sessionWithEdits(t *testing.T, turns int) string {
	t.Helper()
	ws := t.TempDir()
	lines := []string{"package a", "", "func one() {}", "", "func two() {}", "", "func three() {}", ""}
	require.NoError(t, os.WriteFile(filepath.Join(ws, "a.go"), []byte(strings.Join(lines, string(rune(10)))), 0o600))
	id := NewSessionId()
	at := time.Now()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "m", Workspace: ws, CreatedAt: at, UpdatedAt: at, RemoteControl: true}))
	var msgs []parallelworks.ChatMessage
	for i := range turns {
		edit, run := fmt.Sprintf("edit_%d", i), fmt.Sprintf("run_%d", i)
		fn := []string{"one", "two", "three"}[i%3]
		reasoning := "plan " + strconv.Itoa(i)
		msgs = append(msgs,
			parallelworks.ChatMessage{Role: "user", Content: "change " + fn},
			parallelworks.ChatMessage{Role: "assistant", ReasoningContent: &reasoning, ToolCalls: []parallelworks.ToolCall{
				{ID: &edit, Function: parallelworks.FunctionCall{Name: "EditFile", Arguments: jsonString(map[string]string{"path": "a.go", "old_string": "func " + fn + "() {}", "new_string": "func " + fn + "() {}"})}},
				{ID: &run, Function: parallelworks.FunctionCall{Name: "Bash", Arguments: `{"command":"go test"}`}},
			}},
			parallelworks.ChatMessage{Role: "tool", ToolCallID: &edit, Content: "edited"},
			parallelworks.ChatMessage{Role: "tool", ToolCallID: &run, Content: []chatcontent.Part{
				{Type: "text", Text: "ok"},
				{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: tinyPNG(t, uint8(i*10))}},
			}},
			parallelworks.ChatMessage{Role: "assistant", Content: "done " + strconv.Itoa(i)},
		)
	}
	require.NoError(t, AppendMessagesBulk(id, msgs))
	return id
}

// Read back to its start a page at a time, a history is the history read whole: start lines,
// previews and all.
func TestTheEndAndThePagesBeforeItAreTheWholeHistory(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	id := sessionWithEdits(t, 12)
	readBack := func(tail, limit int, previews string) ([]serverapi.HistoryItem, int) {
		t.Helper()
		_, _, end := readEnd(t, fmt.Sprintf("%s/v1/sessions/%s/transcript?tail=%d&older=omit&previews=%s", remote.URL, id, tail, previews), "")
		items := end.Tail.History
		before, prefix, pages := end.Tail.HistoryStart, end.Tail.HistoryPrefix, 0
		for before > 0 {
			status, page, code := readPage(t, remote.URL, id, before, prefix, url.Values{"limit": {strconv.Itoa(limit)}, "previews": {previews}})
			require.Equal(t, http.StatusOK, status, code)
			require.Less(t, page.Start, before)
			require.Len(t, page.Items, before-page.Start)
			items = append(slices.Clone(page.Items), items...)
			before, prefix = page.Start, page.Prefix
			pages++
		}
		return items, pages
	}
	for _, previews := range []string{"", serverapi.PreviewsByRef} {
		whole := readWhole(t, remote.URL+"/v1/sessions/"+id+"?previews="+previews)
		require.True(t, slices.ContainsFunc(whole.History, func(item serverapi.HistoryItem) bool { return item.StartLine > 1 }), "the edits are numbered")
		for _, tail := range []int{1, 4, 200} {
			for _, limit := range []int{1, 3, 400} {
				items, _ := readBack(tail, limit, previews)
				assert.Equal(t, whole.History, items, "tail %d, pages of %d, previews %q", tail, limit, previews)
			}
		}
	}

	whole := readWhole(t, remote.URL+"/v1/sessions/"+id+"?previews="+serverapi.PreviewsByRef)
	s.previewsByRef = previewsByRef{}
	_, pages := readBack(1, 3, serverapi.PreviewsByRef)
	require.Greater(t, pages, 2)
	for _, item := range whole.History {
		for _, image := range item.Images {
			assert.True(t, s.previewsByRef.names(id, serverapi.OriginalRefDigest(image.Ref)), "each page's previews are served by their refs, not only the last one's")
		}
	}
}

// A hosted session's history is read from memory and a saved one's from its file, and a reader
// that read one and pages the other holds the same history.
func TestAHostedSessionAndItsFileNameTheirHistoryAlike(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	id := NewSessionId()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m", RemoteControl: new(true)}, false, false)
	require.NoError(t, err)
	reasoning, call := "think it over", "call_1"
	final := parallelworks.ChatMessage{Role: "assistant", Content: "it is fine"}
	markTerminalTurn(&final, "turn-1")
	for _, msg := range []parallelworks.ChatMessage{
		{Role: "user", Content: "look at a.go"},
		{Role: "assistant", Content: "reading", ReasoningContent: &reasoning, ToolCalls: []parallelworks.ToolCall{{ID: &call, Function: parallelworks.FunctionCall{Name: "ReadFile", Arguments: `{"path":"a.go"}`}}}},
		{Role: "tool", ToolCallID: &call, Content: "package a"},
		final,
		{Role: "user", Content: "and b.go"},
		{Role: "assistant", Content: "also fine"},
	} {
		ls.agent.appendMessage(msg)
	}
	endURL := remote.URL + "/v1/sessions/" + id + "/transcript?tail=2&older=omit"
	hosted := readWhole(t, remote.URL+"/v1/sessions/"+id)
	_, _, hostedEnd := readEnd(t, endURL, "")
	require.True(t, slices.ContainsFunc(hosted.History, func(item serverapi.HistoryItem) bool { return item.TurnId != "" }), "a turn's last word names its turn")
	require.True(t, slices.ContainsFunc(hosted.History, func(item serverapi.HistoryItem) bool { return item.CallId != "" }))

	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	require.Nil(t, s.get(id))
	saved := readWhole(t, remote.URL+"/v1/sessions/"+id)
	_, _, savedEnd := readEnd(t, endURL, "")
	require.Len(t, saved.History, len(hosted.History))
	for n := range len(hosted.History) + 1 {
		assert.Equal(t, serverapi.HistoryPrefix(hosted.History[:n]), serverapi.HistoryPrefix(saved.History[:n]), "the first %d items", n)
	}
	require.Positive(t, hostedEnd.Tail.HistoryStart)
	assert.Equal(t, hostedEnd.Tail.HistoryStart, savedEnd.Tail.HistoryStart)
	assert.Equal(t, hostedEnd.Tail.HistoryPrefix, savedEnd.Tail.HistoryPrefix)
}
