package code

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
)

// A page reads a session's transcript again each time the session is opened, over the machine's
// tunnel, and a session nobody is driving has not changed since.
func TestARemoteTranscriptIsNotSentAgainWhileItIsUnchanged(t *testing.T) {
	_, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	const id = "20240101-000000-aaaa"
	seedRemoteSession(t, id, "first prompt")
	read := func(base, query, ifNoneMatch string) (int, http.Header, *serverapi.SessionDetail) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/v1/sessions/"+id+query, nil)
		require.NoError(t, err)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		if len(body) == 0 {
			return resp.StatusCode, resp.Header, nil
		}
		var detail serverapi.SessionDetail
		require.NoError(t, json.Unmarshal(body, &detail))
		return resp.StatusCode, resp.Header, &detail
	}

	status, header, detail := read(remote.URL, "", "")
	require.Equal(t, http.StatusOK, status)
	require.Len(t, detail.History, 1)
	tag := header.Get("ETag")
	require.NotEmpty(t, tag)
	require.Equal(t, serverapi.QuoteTag(serverapi.TranscriptTag(detail)), tag, "the tag names the transcript sent")

	status, header, detail = read(remote.URL, "", tag)
	require.Equal(t, http.StatusNotModified, status)
	require.Nil(t, detail)
	require.Equal(t, tag, header.Get("ETag"))

	// The same session read another way is another answer, with its own tag.
	status, header, _ = read(remote.URL, "?previews=refs", "")
	require.Equal(t, http.StatusOK, status)
	require.NotEmpty(t, header.Get("ETag"))

	require.NoError(t, AppendMessageAs(id, parallelworks.ChatMessage{Role: "assistant", Content: "an answer"}, ""))
	status, header, detail = read(remote.URL, "", tag)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, detail.History, 2)
	changed := header.Get("ETag")
	require.NotEqual(t, tag, changed)

	status, _, detail = read(remote.URL, "", `W/"some-other-transcript"`)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, detail.History, 2)

	// A window on this machine reads the transcript beside it, and always gets it.
	status, header, detail = read(local.URL, "", changed)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, detail.History, 2)
	require.Empty(t, header.Values("ETag"))
}
