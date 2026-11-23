package code

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/httpheaders"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type tailFirst struct {
	Tail  serverapi.SessionDetail `json:"tail"`
	Older []serverapi.HistoryItem `json:"older"`
}

func seedLongRemoteSession(t *testing.T, id string, turns int) {
	t.Helper()
	seedRemoteSession(t, id, "first prompt")
	for i := range turns {
		require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "answer " + strconv.Itoa(i)}, ""))
		require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "question " + strconv.Itoa(i)}, ""))
	}
}

func readRemotely(t *testing.T, url, ifNoneMatch string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, body
}

// The platform reads a transcript over the machine's tunnel, where the end of a long one can be
// shown long before the rest has crossed: it is the whole read, in two parts, named the same.
func TestARemoteTranscriptIsReadTailFirst(t *testing.T) {
	_, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	const id = "20240101-000000-aaaa"
	seedLongRemoteSession(t, id, 4)

	status, header, body := readRemotely(t, remote.URL+"/v1/sessions/"+id, "")
	require.Equal(t, http.StatusOK, status)
	var whole serverapi.SessionDetail
	require.NoError(t, json.Unmarshal(body, &whole))
	require.Len(t, whole.History, 9)
	assert.NotContains(t, string(body), `"historyStart"`, "a whole history starts at the start")
	tag := header.Get("ETag")
	require.NotEmpty(t, tag)

	status, header, body = readRemotely(t, remote.URL+"/v1/sessions/"+id+"/transcript?tail=3", "")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, tag, header.Get("ETag"), "the transcript is named as the whole read names it")
	assert.Equal(t, "application/json", header.Get("Content-Type"))
	var split tailFirst
	require.NoError(t, json.Unmarshal(body, &split))
	at := serverapi.TailStart(whole.History, 3)
	require.Positive(t, at)
	assert.Equal(t, whole.History[:at], split.Older)
	assert.Equal(t, whole.History[at:], split.Tail.History)
	assert.Equal(t, at, split.Tail.HistoryStart, "the tail says where in the history it starts")
	split.Tail.History, split.Tail.HistoryStart = whole.History, 0
	assert.Equal(t, whole, split.Tail)

	_, _, body = readRemotely(t, remote.URL+"/v1/sessions/"+id+"/transcript?tail=100", "")
	require.NoError(t, json.Unmarshal(body, &split))
	assert.Len(t, split.Tail.History, 9)
	assert.NotContains(t, string(body), `"historyStart"`, "a tail that is the whole history starts at the start")

	status, header, body = readRemotely(t, remote.URL+"/v1/sessions/"+id+"/transcript?tail=3", tag)
	assert.Equal(t, http.StatusNotModified, status)
	assert.Empty(t, body)
	assert.Equal(t, tag, header.Get("ETag"))

	_, refs, _ := readRemotely(t, remote.URL+"/v1/sessions/"+id+"?previews=refs", "")
	_, refsSplit, _ := readRemotely(t, remote.URL+"/v1/sessions/"+id+"/transcript?tail=3&previews=refs", "")
	assert.Equal(t, refs.Get("ETag"), refsSplit.Get("ETag"))

	status, header, body = readRemotely(t, local.URL+"/v1/sessions/"+id+"/transcript?tail=3", tag)
	require.Equal(t, http.StatusOK, status, "a window on this machine always gets the transcript")
	assert.Empty(t, header.Values("ETag"))
	require.NoError(t, json.Unmarshal(body, &split))
	assert.Len(t, split.Older, at)
	assert.Equal(t, at, split.Tail.HistoryStart)
}

// The transcript in two parts is the transcript: whoever may not read the one may not read the other.
func TestTheTranscriptTailFirstIsRefusedWhereTheSessionIs(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	ws := t.TempDir()
	closedId, openId := NewSessionId(), NewSessionId()
	for id, open := range map[string]bool{closedId: false, openId: true} {
		_, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: ws, Model: "o:p/m", RemoteControl: new(open)}, false, false)
		require.NoError(t, err)
		require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: "hi"}, ""))
	}
	unknownId := NewSessionId()
	same := func(name string) {
		t.Helper()
		for _, c := range []struct{ base, id string }{
			{remote.URL, closedId}, {remote.URL, openId}, {remote.URL, unknownId}, {remote.URL, "not-an-id"},
			{local.URL, closedId}, {local.URL, openId}, {local.URL, unknownId},
		} {
			wholeStatus, wholeBody := do(t, http.MethodGet, c.base+"/v1/sessions/"+c.id, nil)
			splitStatus, splitBody := do(t, http.MethodGet, c.base+"/v1/sessions/"+c.id+"/transcript?tail=1", nil)
			assert.Equal(t, wholeStatus, splitStatus, "%s %s %s", name, c.base, c.id)
			if wholeStatus >= http.StatusBadRequest {
				var wholeProblem, splitProblem struct{ Code string }
				require.NoError(t, json.Unmarshal(wholeBody, &wholeProblem))
				require.NoError(t, json.Unmarshal(splitBody, &splitProblem))
				assert.Equal(t, wholeProblem.Code, splitProblem.Code, "%s %s %s", name, c.base, c.id)
			}
		}
	}
	same("hosted")
	status, _ := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+closedId+"/transcript", nil)
	require.Equal(t, http.StatusForbidden, status, "a session its owner has not opened to the web is refused")

	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	require.Nil(t, s.get(closedId))
	same("evicted")
}

// flushRecorder is the connection below the daemon's compression: what had crossed it at each flush.
type flushRecorder struct {
	http.ResponseWriter
	written bytes.Buffer
	flushed []int
}

func (f *flushRecorder) Write(p []byte) (int, error) {
	f.written.Write(p)
	return f.ResponseWriter.Write(p)
}

func (f *flushRecorder) Flush() {
	f.flushed = append(f.flushed, f.written.Len())
	if flusher, ok := f.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// The reply to the platform is compressed, which would otherwise hold the tail back with the rest.
func TestATranscriptsTailCrossesTheTunnelBeforeItsOlderHistory(t *testing.T) {
	s, _ := newTestServer(t)
	const id = "20240101-000000-bbbb"
	seedLongRemoteSession(t, id, 40)
	conn := &flushRecorder{}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn.ResponseWriter = w
		s.handler().ServeHTTP(conn, r)
	}))
	t.Cleanup(daemon.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, daemon.URL+"/v1/sessions/"+id+"/transcript?tail=4", nil)
	require.NoError(t, err)
	req.Header.Set(httpheaders.UserHeader, "owner")
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "gzip", resp.Header.Get("Content-Encoding"))

	require.NotEmpty(t, conn.flushed, "the tail is flushed")
	sent := conn.written.Bytes()[:conn.flushed[0]]
	zr, err := gzip.NewReader(bytes.NewReader(sent))
	require.NoError(t, err)
	crossed, _ := io.ReadAll(zr)
	head, rest, found := bytes.Cut(crossed, []byte(`,"older":[`))
	require.True(t, found, "the tail has crossed by the first flush: %q", crossed)
	assert.Empty(t, rest, "and the older history has not")
	var early struct{ Tail serverapi.SessionDetail }
	require.NoError(t, json.Unmarshal(append(head, '}'), &early))
	assert.Len(t, early.Tail.History, 4)
	assert.Less(t, conn.flushed[0], conn.written.Len())
}
