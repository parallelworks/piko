package piko

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

// A preview is tens of kilobytes, and over a slow connection what the session says next waits
// behind it on the feed. A reader that loads previews by their refs draws the picture once it
// is in view.
func TestARemoteFeedLeavesAToolsImagePreviewsToTheirRefs(t *testing.T) {
	s, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	const id = "20240101-000000-3c3c"
	seedRemoteSession(t, id, "look at the page")
	previews := imagePreviews([]modelimage.Attachment{{Mime: "image/png", Data: screenshot(t, 77)}})
	require.Len(t, previews, 1)
	require.NotEmpty(t, previews[0].Ref)
	require.NotEmpty(t, previews[0].Data)
	read := serverapi.StreamEvent{Type: serverapi.EventImages, Seq: 5, Images: previews}
	sent := serverapi.StreamEvent{Type: serverapi.EventUserMessage, Seq: 6, Content: "mine", Images: previews}

	watch := func(base, query string) *websocket.Conn {
		t.Helper()
		conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(base, "http")+"/v1/sessions/"+id+"/events?after=0"+query, nil)
		if resp != nil {
			defer resp.Body.Close()
		}
		require.NoError(t, err)
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	byRef, inline, own := watch(remote.URL, "&previews=refs"), watch(remote.URL, ""), watch(local.URL, "&previews=refs")
	// Nothing hosts the session, so its watchers are parked, and take what is sent to them.
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.pending[id]) == 3
	}, 5*time.Second, 10*time.Millisecond)
	s.mu.Lock()
	for ch := range s.pending[id] {
		ch <- read
		ch <- sent
	}
	s.mu.Unlock()
	next := func(conn *websocket.Conn) serverapi.StreamEvent {
		t.Helper()
		var ev serverapi.StreamEvent
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		require.NoError(t, conn.ReadJSON(&ev))
		return ev
	}

	got := next(byRef)
	require.Equal(t, serverapi.EventImages, got.Type)
	require.Len(t, got.Images, 1)
	require.Empty(t, got.Images[0].Data)
	left := previews[0]
	left.Data = got.Images[0].Data
	require.Equal(t, left, got.Images[0], "all but the preview comes with the image: its ref, its size, what it is")
	require.Positive(t, got.Images[0].Width)

	// The preview is there for the asking at once, though no transcript holds the image yet.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, remote.URL+"/v1/sessions/"+id+"/images/"+previews[0].Ref+"?preview=true", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	require.Equal(t, previews[0].Data, body)

	// A message's own images keep their previews: its sender is showing them already.
	require.Equal(t, previews, next(byRef).Images)
	// A reader that did not ask, and a window on this machine, are sent the previews as before.
	require.Equal(t, previews, next(inline).Images)
	require.Equal(t, previews, next(inline).Images)
	require.Equal(t, previews, next(own).Images)
	// The event is every watcher's: leaving its preview out for one changes nothing for the rest.
	require.NotEmpty(t, read.Images[0].Data)
}
