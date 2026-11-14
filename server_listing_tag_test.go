package code

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/require"
)

func seedRemoteSession(t *testing.T, id, prompt string) {
	t.Helper()
	at := time.Now()
	require.NoError(t, SaveSession(&Session{Id: id, Model: "m", Workspace: "/w", CreatedAt: at, UpdatedAt: at, RemoteControl: true}))
	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "user", Content: prompt}, ""))
}

// A page polls its sessions every few seconds over the machine's tunnel, and they seldom change
// between two polls.
func TestARemoteListingIsNotSentAgainWhileItIsUnchanged(t *testing.T) {
	_, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	seedRemoteSession(t, "20240101-000000-aaaa", "first prompt")
	list := func(base, ifNoneMatch string) (int, http.Header, []serverapi.Session) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/v1/sessions", nil)
		require.NoError(t, err)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		var rows []serverapi.Session
		if len(body) > 0 {
			require.NoError(t, json.Unmarshal(body, &rows))
		}
		return resp.StatusCode, resp.Header, rows
	}

	status, header, rows := list(remote.URL, "")
	require.Equal(t, http.StatusOK, status)
	require.Len(t, rows, 1)
	tag := header.Get("ETag")
	require.NotEmpty(t, tag)
	require.Equal(t, serverapi.QuoteTag(serverapi.ListTag(rows)), tag, "the tag names the rows sent")

	status, header, rows = list(remote.URL, tag)
	require.Equal(t, http.StatusNotModified, status)
	require.Empty(t, rows)
	require.Equal(t, tag, header.Get("ETag"))
	_, ok := serverapi.DecodeStatusHeader(header.Get(serverapi.StatusHeader))
	require.True(t, ok, "the daemon's status still comes with a listing that is not sent again")

	seedRemoteSession(t, "20240101-000001-bbbb", "second prompt")
	status, header, rows = list(remote.URL, tag)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, rows, 2)
	changed := header.Get("ETag")
	require.NotEqual(t, tag, changed)

	status, _, rows = list(remote.URL, `W/"some-other-listing"`)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, rows, 2)

	// A window on this machine reads its rows from memory beside it, and always gets them.
	status, header, rows = list(local.URL, changed)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, rows, 2)
	require.Empty(t, header.Values("ETag"))
}

func TestAnIfNoneMatchValueNamesTheTagsItHolds(t *testing.T) {
	for held, tags := range map[string][]string{
		``:                       nil,
		`W/"abc"`:                {"abc"},
		`"abc"`:                  {"abc"},
		`W/"abc", "d.e:f" ,W/""`: {"abc", "d.e:f"},
		`abc`:                    nil,
		`*`:                      nil,
	} {
		require.Equal(t, tags, serverapi.HeldTags(held), "%q", held)
	}
	require.True(t, serverapi.TagHeld(`"other", W/"abc"`, "abc"))
	require.False(t, serverapi.TagHeld(`W/"abc"`, "ab"))
	require.False(t, serverapi.TagHeld(`W/""`, ""), "a listing with no tag matches nothing")
	require.Empty(t, serverapi.QuoteTag(""))

	rows := []serverapi.Session{{Id: "a"}, {Id: "b"}}
	require.Equal(t, serverapi.ListTag(rows), serverapi.ListTag([]serverapi.Session{{Id: "a"}, {Id: "b"}}))
	require.NotEqual(t, serverapi.ListTag(rows), serverapi.ListTag([]serverapi.Session{{Id: "b"}, {Id: "a"}}), "the order is part of the listing")
	require.NotEqual(t, serverapi.ListTag(rows), serverapi.ListTag(rows[:1]))
}
