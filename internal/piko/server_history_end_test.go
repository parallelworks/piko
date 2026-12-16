package piko

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readWhole(t *testing.T, url string) serverapi.SessionDetail {
	t.Helper()
	status, _, body := readRemotely(t, url, "")
	require.Equal(t, http.StatusOK, status, "%s", body)
	var whole serverapi.SessionDetail
	require.NoError(t, json.Unmarshal(body, &whole))
	return whole
}

func readEnd(t *testing.T, url, ifNoneMatch string) (int, http.Header, tailFirst) {
	t.Helper()
	status, header, body := readRemotely(t, url, ifNoneMatch)
	var end tailFirst
	if status == http.StatusOK {
		require.NoError(t, json.Unmarshal(body, &end))
		require.NotNil(t, end.Older)
		require.Empty(t, end.Older, "the history before the end is not sent")
	}
	return status, header, end
}

// A reader of a long session shows its end, and reads what came before only as it scrolls back.
func TestTheEndOfARemoteTranscriptIsReadWithoutTheRest(t *testing.T) {
	_, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	const id = "20240101-000000-aaaa"
	seedLongRemoteSession(t, id, 40)
	whole := readWhole(t, remote.URL+"/v1/sessions/"+id)
	at := serverapi.TailStart(whole.History, 10)
	require.Positive(t, at)
	url := remote.URL + "/v1/sessions/" + id + "/transcript?tail=10&older=omit"

	status, header, end := readEnd(t, url, "")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, whole.History[at:], end.Tail.History)
	assert.Equal(t, at, end.Tail.HistoryStart)
	assert.Equal(t, serverapi.HistoryPrefix(whole.History[:at]), end.Tail.HistoryPrefix)
	assert.Equal(t, serverapi.HistoryPrefix(whole.History), end.Tail.HistoryRevision)
	assert.Equal(t, serverapi.Earlier(whole.History, at), end.Tail.Earlier)
	require.NotNil(t, end.Tail.Earlier)
	assert.Len(t, end.Tail.Earlier.Prompts, 1+at/2, "the prompts before the end")
	tag := header.Get("ETag")
	assert.Equal(t, serverapi.QuoteTag(serverapi.TranscriptTag(&end.Tail)), tag, "the tag names what was sent")
	rest := end.Tail
	rest.History, rest.HistoryStart, rest.HistoryPrefix, rest.Earlier = whole.History, 0, "", nil
	assert.Equal(t, whole, rest, "the session is read as a whole read reads it")

	status, header, _ = readEnd(t, url, tag)
	assert.Equal(t, http.StatusNotModified, status)
	assert.Equal(t, tag, header.Get("ETag"))

	_, _, near := readEnd(t, url+"&since="+strconv.Itoa(at-6), "")
	assert.Equal(t, at-6, near.Tail.HistoryStart, "a reader holding the history from nearer the end is sent it from there")
	assert.Equal(t, whole.History[at-6:], near.Tail.History)
	assert.Equal(t, serverapi.HistoryPrefix(whole.History[:at-6]), near.Tail.HistoryPrefix)
	_, _, far := readEnd(t, url+"&since="+strconv.Itoa(at-21), "")
	assert.Equal(t, at, far.Tail.HistoryStart, "but not from further back than twice the end")

	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "one more"}, ""))
	status, header, grown := readEnd(t, url+"&since="+strconv.Itoa(at), tag)
	require.Equal(t, http.StatusOK, status)
	assert.NotEqual(t, tag, header.Get("ETag"))
	assert.Equal(t, end.Tail.HistoryPrefix, grown.Tail.HistoryPrefix, "what came before the end holds as the history grows")
	assert.Equal(t, "one more", grown.Tail.History[len(grown.Tail.History)-1].Text)

	status, header, mine := readEnd(t, local.URL+"/v1/sessions/"+id+"/transcript?tail=10&older=omit", tag)
	require.Equal(t, http.StatusOK, status, "a window on this machine always gets the end")
	assert.Empty(t, header.Values("ETag"))
	assert.Equal(t, at+1, mine.Tail.HistoryStart)

	const short = "20240101-000000-bbbb"
	seedRemoteSession(t, short, "only a prompt")
	status, _, body := readRemotely(t, remote.URL+"/v1/sessions/"+short+"/transcript?older=omit", "")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, string(body), `"historyPrefix":"`+serverapi.HistoryPrefix(nil)+`"`, "a reader of the whole history still learns it can page")
	assert.NotContains(t, string(body), `"historyStart"`)
	assert.NotContains(t, string(body), `"earlier"`)
}
