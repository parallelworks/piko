package piko

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func historyQuery(before int, prefix string, more url.Values) string {
	query := url.Values{"before": {strconv.Itoa(before)}, "prefix": {prefix}}
	maps.Copy(query, more)
	return query.Encode()
}

func readPage(t *testing.T, base, id string, before int, prefix string, more url.Values) (int, serverapi.HistoryPage, string) {
	t.Helper()
	status, _, body := readRemotely(t, base+"/v1/sessions/"+id+"/history?"+historyQuery(before, prefix, more), "")
	var page serverapi.HistoryPage
	var problem struct{ Code string }
	if status == http.StatusOK {
		require.NoError(t, json.Unmarshal(body, &page))
	} else {
		require.NoError(t, json.Unmarshal(body, &problem), "%s", body)
	}
	return status, page, problem.Code
}

func search(t *testing.T, base, id, q string, before int, prefix string) (int, serverapi.HistorySearch, string) {
	t.Helper()
	status, _, body := readRemotely(t, base+"/v1/sessions/"+id+"/search?"+historyQuery(before, prefix, url.Values{"q": {q}}), "")
	var found serverapi.HistorySearch
	var problem struct{ Code string }
	if status == http.StatusOK {
		require.NoError(t, json.Unmarshal(body, &found))
	} else {
		require.NoError(t, json.Unmarshal(body, &problem), "%s", body)
	}
	return status, found, problem.Code
}

// A page and a search answer about the history their reader holds: an append since leaves it as
// it was, and a rewrite of it is refused, as the reader must read it again.
func TestAPageOfHistoryIsReadWhileWhatCameBeforeItHolds(t *testing.T) {
	_, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	const id = "20240101-000000-aaaa"
	seedLongRemoteSession(t, id, 40)
	_, _, end := readEnd(t, remote.URL+"/v1/sessions/"+id+"/transcript?tail=10&older=omit", "")
	at, prefix := end.Tail.HistoryStart, end.Tail.HistoryPrefix
	require.Positive(t, at)

	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "later"}, ""))
	whole := readWhole(t, remote.URL+"/v1/sessions/"+id)
	status, page, _ := readPage(t, remote.URL, id, at, prefix, url.Values{"limit": {"7"}})
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, at-7, page.Start)
	assert.Equal(t, whole.History[at-7:at], page.Items)
	assert.Equal(t, serverapi.HistoryPrefix(whole.History[:at-7]), page.Prefix)
	for _, limit := range []int{6, 7} {
		status, paged, _ := readPage(t, remote.URL, id, at, prefix, url.Values{"limit": {strconv.Itoa(limit)}})
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, at-limit, paged.Start)
		if paged.Items[0].Kind == "user" {
			assert.Empty(t, paged.Prompt, "a page that begins with a prompt pins none before it")
			continue
		}
		require.Equal(t, "user", whole.History[paged.Start-1].Kind)
		assert.Equal(t, whole.History[paged.Start-1].Text, paged.Prompt, "a page that begins partway through a turn names the turn's prompt, though it holds later ones")
	}
	status, page, _ = readPage(t, remote.URL, id, page.Start, page.Prefix, nil)
	require.Equal(t, http.StatusOK, status)
	assert.Zero(t, page.Start, "a page reaches as far back as its caps allow")
	assert.Equal(t, whole.History[:at-7], page.Items)
	assert.Empty(t, page.Prompt, "no prompt comes before the first item")

	status, found, _ := search(t, remote.URL, id, "ANSWER 7", at, prefix)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, serverapi.HistorySearch{Matches: []int{15}}, found)
	status, found, _ = search(t, remote.URL, id, "nothing says this", at, prefix)
	require.Equal(t, http.StatusOK, status)
	assert.NotNil(t, found.Matches, "no match is an empty list")
	assert.Empty(t, found.Matches)

	status, _, code := readPage(t, remote.URL, id, len(whole.History)+1, serverapi.HistoryPrefix(whole.History), nil)
	assert.Equal(t, http.StatusConflict, status, "a history shorter than the reader holds was rewritten")
	assert.Equal(t, "history_changed", code)

	path, err := sessionFilePath(id)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	rewritten := bytes.Replace(data, []byte(`"question 2"`), []byte(`"question two"`), 1)
	require.NotEqual(t, data, rewritten)
	require.NoError(t, os.WriteFile(path, rewritten, 0o600))
	status, _, code = readPage(t, remote.URL, id, at, prefix, nil)
	assert.Equal(t, http.StatusConflict, status, "a page of a rewritten history is refused")
	assert.Equal(t, "history_changed", code)
	status, _, code = search(t, remote.URL, id, "answer 7", at, prefix)
	assert.Equal(t, http.StatusConflict, status, "and so is a search of it")
	assert.Equal(t, "history_changed", code)
	status, _, _ = search(t, remote.URL, id, "answer 7", 0, serverapi.HistoryPrefix(nil))
	assert.Equal(t, http.StatusOK, status, "a reader that holds nothing before the end may always search")
}

// The page and search routes are the transcript's, so whoever may not read the one may not read the others.
func TestPagesAndSearchesOfHistoryAreRefusedWhereTheTranscriptIs(t *testing.T) {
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
			for _, route := range []string{"/history?before=1&prefix=x", "/search?q=hi&before=0&prefix=" + url.QueryEscape(serverapi.HistoryPrefix(nil))} {
				status, body := do(t, http.MethodGet, c.base+"/v1/sessions/"+c.id+route, nil)
				if wholeStatus < http.StatusBadRequest {
					assert.Contains(t, []int{http.StatusOK, http.StatusConflict}, status, "%s %s %s %s", name, c.base, c.id, route)
					continue
				}
				assert.Equal(t, wholeStatus, status, "%s %s %s %s", name, c.base, c.id, route)
				var wholeProblem, problem struct{ Code string }
				require.NoError(t, json.Unmarshal(wholeBody, &wholeProblem))
				require.NoError(t, json.Unmarshal(body, &problem))
				assert.Equal(t, wholeProblem.Code, problem.Code, "%s %s %s %s", name, c.base, c.id, route)
			}
		}
	}
	same("hosted")
	status, _ := do(t, http.MethodGet, remote.URL+"/v1/sessions/"+closedId+"/search?q=hi&before=0&prefix=x", nil)
	require.Equal(t, http.StatusForbidden, status, "a session its owner has not opened to the web is refused")

	s.sweepIdle(time.Now().Add(2 * sessionIdleTimeout))
	require.Nil(t, s.get(closedId))
	same("evicted")
}
