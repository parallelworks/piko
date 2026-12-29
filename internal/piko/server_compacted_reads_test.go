package piko

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var decidedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// hostCompactedSession hosts a session compacted twice, whose first span names a plan, edits a
// file and holds an approved call; it returns the session's workspace and plan.
func hostCompactedSession(t *testing.T, s *appServer, id string) (workspace, plan string) {
	t.Helper()
	workspace = t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "a.go"), []byte("package a\n\nconst x = 2\n"), 0o600))
	plans, err := statedirs.Plans()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(plans, 0o700))
	plan = filepath.Join(plans, id+".md")
	require.NoError(t, os.WriteFile(plan, []byte("first plan"), 0o600))
	require.NoError(t, SaveSession(&Session{Id: id, Model: "o:p/m", Workspace: workspace, CreatedAt: time.Now(), UpdatedAt: time.Now(), RemoteControl: true}))

	appendAll := func(msgs ...parallelworks.ChatMessage) {
		t.Helper()
		for _, msg := range msgs {
			require.NoError(t, AppendMessageAs(id, msg, ""))
		}
	}
	turn := func(n int, tool, args string) {
		t.Helper()
		call := "call_" + strconv.Itoa(n)
		appendAll(
			parallelworks.ChatMessage{Role: "user", Content: "prompt " + strconv.Itoa(n)},
			parallelworks.ChatMessage{Role: "assistant", Content: "looking " + strconv.Itoa(n), ToolCalls: []parallelworks.ToolCall{{ID: new(call), Function: parallelworks.FunctionCall{Name: tool, Arguments: args}}}},
			parallelworks.ChatMessage{Role: "tool", ToolCallID: new(call), Content: "result " + strconv.Itoa(n)},
			parallelworks.ChatMessage{Role: "assistant", Content: "answer " + strconv.Itoa(n)},
		)
	}
	compact := func(summary string, n int) {
		t.Helper()
		PersistCompaction(id, []parallelworks.ChatMessage{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: compactSummaryMarker + "\n\n" + summary},
			{Role: "assistant", Content: "answer " + strconv.Itoa(n)},
		}, SessionCompaction{Summary: summary, OriginalCount: 4 * n}, nil)
	}

	var shot bytes.Buffer
	require.NoError(t, png.Encode(&shot, image.NewRGBA(image.Rect(0, 0, 8, 8))))
	appendAll(
		parallelworks.ChatMessage{Role: "user", Content: "<command-input>/plan</command-input>\n<command-stdout>" + plan + "</command-stdout>"},
		parallelworks.ChatMessage{Role: "user", Content: []chatcontent.Part{
			{Type: "text", Text: "look"},
			{Type: "image_url", ImageURL: &chatcontent.ImageURL{URL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(shot.Bytes())}},
		}},
	)
	turn(0, "EditFile", `{"path":"a.go","old_string":"const x = 1","new_string":"const x = 2"}`)
	require.NoError(t, AppendDecision(id, serverapi.ToolDecision{CallId: "call_0", By: serverapi.DecisionByUser, Status: serverapi.DecisionApproved, At: decidedAt}))
	n := 1
	for ; n < 12; n++ {
		turn(n, "ReadFile", `{"path":"a.go"}`)
	}
	compact("first summary", n-1)
	for ; n < 24; n++ {
		turn(n, "ReadFile", `{"path":"a.go"}`)
	}
	compact("second summary", n-1)
	for ; n < 30; n++ {
		turn(n, "ReadFile", `{"path":"a.go"}`)
	}

	_, err = s.createSession(id, serverapi.CreateSessionRequest{Workspace: workspace}, true, false)
	require.NoError(t, err)
	require.True(t, s.get(id).agent.Compacted())
	return workspace, plan
}

// uncachedHistory is the session's history as a daemon that has kept nothing of its file reads it,
// as a reader across the wire decodes it.
func uncachedHistory(t *testing.T, s *appServer, id string) []serverapi.HistoryItem {
	t.Helper()
	fresh := &appServer{sessions: map[string]*liveSession{id: s.get(id)}}
	detail, err := fresh.sessionRead(id, true)
	require.NoError(t, err)
	data, err := json.Marshal(detail.History)
	require.NoError(t, err)
	var history []serverapi.HistoryItem
	require.NoError(t, json.Unmarshal(data, &history))
	return history
}

// A compacted session's file alone holds what compaction took out of its conversation, so a
// hosted one reads its file again only once the file's size or mtime has moved.
func TestWhatCompactionTookOutIsReadOncePerChangeOfTheFile(t *testing.T) {
	s, _ := newTestServer(t)
	const id = "20240101-000000-aaaa"
	hostCompactedSession(t, s, id)
	read := func() []string {
		t.Helper()
		return historyTexts(t, s, id)
	}
	uncached := func() []string {
		t.Helper()
		return historyTexts(t, &appServer{sessions: map[string]*liveSession{id: s.get(id)}}, id)
	}
	first := read()
	require.Equal(t, uncached(), first)
	require.Contains(t, first, "prompt 3")

	rewriteKeepingStamp(t, id, `"prompt 3"`, `"PROMPT 3"`)
	assert.Equal(t, first, read(), "a file with the size and mtime it had was read again")
	require.Contains(t, uncached(), "PROMPT 3")

	path, err := sessionFilePath(id)
	require.NoError(t, err)
	written, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "written by another daemon"}, ""))
	require.NoError(t, os.Chtimes(path, written.ModTime(), written.ModTime()))
	assert.Equal(t, uncached(), read(), "a file that grew")
	assert.Contains(t, read(), "PROMPT 3")

	info := rewriteKeepingStamp(t, id, `"PROMPT 3"`, `"Prompt 3"`)
	moved := info.ModTime().Add(time.Hour)
	require.NoError(t, os.Chtimes(path, moved, moved))
	assert.Equal(t, uncached(), read(), "a file of the same size written since")

	transcript := s.get(id).agent.snapshotTranscript()
	summary := parallelworks.ChatMessage{Role: "user", Content: compactSummaryMarker + "\n\nthird summary"}
	PersistCompaction(id, []parallelworks.ChatMessage{summary, transcript[len(transcript)-1]}, SessionCompaction{Summary: "third summary", OriginalCount: 20}, nil)
	assert.Equal(t, uncached(), read(), "a compaction")
	assert.Contains(t, read(), "third summary")

	PersistCompaction(id, transcript[:3], SessionCompaction{Summary: rewindCompaction, OriginalCount: 20}, nil)
	assert.Equal(t, uncached(), read(), "a rewind")
}

// requireReadAsUncached reads the whole of a compacted hosted session, its end, each page before
// the end and a search through it over the wire, as a daemon that has kept nothing of its file reads them.
func requireReadAsUncached(t *testing.T, s *appServer, remote, id, workspace, name string) {
	t.Helper()
	base := remote + "/v1/sessions/" + id
	whole := uncachedHistory(t, s, id)
	require.Equal(t, withStartLines(slices.Clone(whole), workspace), readWhole(t, base).History, "%s: the whole read", name)
	_, _, end := readEnd(t, base+"/transcript?tail=10&older=omit", "")
	at := end.Tail.HistoryStart
	require.Positive(t, at)
	require.Equal(t, withStartLines(slices.Clone(whole[at:]), workspace), end.Tail.History, "%s: the end", name)
	require.Equal(t, serverapi.HistoryPrefix(whole[:at]), end.Tail.HistoryPrefix, name)
	for prefix, pages := end.Tail.HistoryPrefix, 0; at > 0; pages++ {
		require.Less(t, pages, 100)
		status, page, code := readPage(t, remote, id, at, prefix, url.Values{"limit": {"7"}})
		require.Equal(t, http.StatusOK, status, "%s: page before %d: %s", name, at, code)
		require.Equal(t, withStartLines(slices.Clone(whole[page.Start:at]), workspace), page.Items, "%s: the page before %d", name, at)
		at, prefix = page.Start, page.Prefix
	}
	for _, q := range []string{"prompt 3", "first summary", "answer 2", "prompt 27", "nothing says this"} {
		status, found, _ := search(t, remote, id, q, end.Tail.HistoryStart, end.Tail.HistoryPrefix)
		require.Equal(t, http.StatusOK, status)
		matches, truncated := serverapi.SearchHistory(whole, q, serverapi.MaxSearchMatches)
		require.Equal(t, serverapi.HistorySearch{Matches: append([]int{}, matches...), Truncated: truncated}, found, "%s: %q", name, q)
	}
}

// A reader of the end of a compacted hosted session, of each page before it and of a search
// through it is answered as a daemon that has kept nothing of the session's file answers it, with
// who answered each approval and what each plan says as they are now.
func TestACompactedHostedSessionIsPagedAndSearchedAsItIsRead(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	const id = "20240101-000000-aaaa"
	workspace, plan := hostCompactedSession(t, s, id)
	check := func(name string) {
		t.Helper()
		requireReadAsUncached(t, s, remote.URL, id, workspace, name)
	}
	check("first read")
	check("read again")

	whole := uncachedHistory(t, s, id)
	planned := slices.IndexFunc(whole, func(item serverapi.HistoryItem) bool { return item.Kind == "plan_view" })
	require.GreaterOrEqual(t, planned, 0)
	require.Equal(t, "first plan", whole[planned].PlanBody)
	approved := slices.IndexFunc(whole, func(item serverapi.HistoryItem) bool { return item.CallId == "call_0" })
	require.GreaterOrEqual(t, approved, 0)
	require.NotNil(t, whole[approved].Decision)

	require.NoError(t, os.WriteFile(plan, []byte("second plan"), 0o600))
	s.get(id).agent.decisions.set(serverapi.ToolDecision{CallId: "call_5", By: serverapi.DecisionByUser, Status: serverapi.DecisionDenied, At: decidedAt})
	check("a plan rewritten and an approval answered since")
	whole = uncachedHistory(t, s, id)
	require.Equal(t, "second plan", whole[planned].PlanBody)
	require.True(t, slices.ContainsFunc(whole, func(item serverapi.HistoryItem) bool {
		return item.CallId == "call_5" && item.Decision != nil && item.Decision.Status == serverapi.DecisionDenied
	}))
}

// A compacted hosted session whose file can't be read still says at its end that history comes
// before it. Its pages reach back to what can't be read, where the page answers why and a search
// says more may match, and once the file can be read again, the history read before was rewritten.
func TestACompactedHostedSessionWhoseFileCantBeReadSaysHistoryComesBeforeItsEnd(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	const id = "20240101-000000-aaaa"
	workspace, _ := hostCompactedSession(t, s, id)
	whole := uncachedHistory(t, s, id)
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	file, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	texts := func(items []serverapi.HistoryItem) []string {
		var out []string
		for _, item := range items {
			out = append(out, item.Text)
		}
		return out
	}

	base := remote.URL + "/v1/sessions/" + id
	status, _, end := readEnd(t, base+"/transcript?tail=1000&older=omit", "")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, 1, end.Tail.HistoryStart, "the end of a short session still says history comes before it")
	assert.NotContains(t, texts(end.Tail.History), "prompt 3", "what compaction took out")
	assert.Contains(t, texts(end.Tail.History), "prompt 29")

	status, _, end = readEnd(t, base+"/transcript?tail=10&older=omit", "")
	require.Equal(t, http.StatusOK, status)
	at, prefix := end.Tail.HistoryStart, end.Tail.HistoryPrefix
	require.Greater(t, at, 1)
	for pages := 0; at > 1; pages++ {
		require.Less(t, pages, 100)
		status, page, code := readPage(t, remote.URL, id, at, prefix, url.Values{"limit": {"7"}})
		require.Equal(t, http.StatusOK, status, "the page before %d: %s", at, code)
		require.NotContains(t, texts(page.Items), "prompt 3")
		at, prefix = page.Start, page.Prefix
	}
	require.Equal(t, 1, at, "the pages that can be read reach the line standing in for what can't")
	status, _, code := readPage(t, remote.URL, id, at, prefix, nil)
	assert.Equal(t, http.StatusInternalServerError, status, "the page of what can't be read says why")
	assert.NotEqual(t, "history_changed", code)

	status, found, _ := search(t, remote.URL, id, "prompt 3", end.Tail.HistoryStart, end.Tail.HistoryPrefix)
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, found.Matches)
	assert.True(t, found.Truncated, "what can't be read may hold more")

	require.NoError(t, os.WriteFile(path, file, 0o600))
	status, _, code = readPage(t, remote.URL, id, at, prefix, nil)
	assert.Equal(t, http.StatusConflict, status, "read again, the history before the reader's place is another")
	assert.Equal(t, "history_changed", code)
	status, _, end = readEnd(t, base+"/transcript?tail=1000&older=omit", "")
	require.Equal(t, http.StatusOK, status)
	assert.Zero(t, end.Tail.HistoryStart)
	assert.Equal(t, withStartLines(slices.Clone(whole), workspace), end.Tail.History)
}

// Each reader numbers the edits and takes the previews out of the history it is given, so no two
// are given the same one, from the first read on.
func TestACompactedHostedSessionIsReadByManyAtOnce(t *testing.T) {
	s, _ := newTestServer(t)
	const id = "20240101-000000-aaaa"
	hostCompactedSession(t, s, id)
	want := historyTexts(t, &appServer{sessions: map[string]*liveSession{id: s.get(id)}}, id)
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for range 10 {
				detail, err := s.sessionDetail(id)
				if err != nil {
					t.Error(err)
					return
				}
				s.leavePreviewsToRefs(id, detail.History)
				var texts []string
				for _, item := range detail.History {
					texts = append(texts, item.Text)
				}
				if !slices.Equal(want, texts) {
					t.Errorf("read %q, want %q", texts, want)
					return
				}
			}
		})
	}
	readers.Wait()
}

// padSessionFile grows a session's file to size, ending it with a line no reader takes for one.
func padSessionFile(t *testing.T, id string, size int64) {
	t.Helper()
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	require.NoError(t, os.Truncate(path, size-1))
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString("\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// keptCompacted reports whether what compaction took out of a hosted session is kept as its file is now.
func keptCompacted(t *testing.T, s *appServer, id string) bool {
	t.Helper()
	path, err := sessionFilePath(id)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	_, ok := s.compacted.find(path, info)
	return ok
}

// What is kept of compacted hosted sessions is bounded by the size of their files, each and all together.
func TestWhatIsKeptOfCompactedHostedSessionsIsBoundedByTheirFiles(t *testing.T) {
	s, _ := newTestServer(t)
	pad := func(id string, size int64) {
		t.Helper()
		padSessionFile(t, id, size)
	}
	kept := func(id string) bool {
		t.Helper()
		return keptCompacted(t, s, id)
	}
	read := func(id string) {
		t.Helper()
		require.Contains(t, historyTexts(t, s, id), "prompt 3")
	}
	const most = maxKeptReadBytes * 5 / 8
	a, b, c := "20240101-000000-aaaa", "20240101-000000-bbbb", "20240101-000000-cccc"
	for id, size := range map[string]int64{a: most, b: most, c: maxKeptReadBytes + 1} {
		hostCompactedSession(t, s, id)
		pad(id, size)
	}

	read(a)
	assert.True(t, kept(a))
	read(b)
	assert.True(t, kept(b))
	assert.False(t, kept(a), "the oldest is let go for one that does not fit beside it")
	read(a)
	assert.True(t, kept(a), "and kept again once read")
	assert.False(t, kept(b))

	read(c)
	assert.False(t, kept(c), "one larger than the bound is not kept")
	assert.True(t, kept(a), "nor does it push out what is")
}
