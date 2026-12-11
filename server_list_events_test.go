package code

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/internal/httpheaders"
)

func dialListFeed(t *testing.T, url string, header http.Header) *websocket.Conn {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(url, "http")+"/v1/events", header)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func nextListEvent(t *testing.T, conn *websocket.Conn) serverapi.SessionsChangedEvent {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var ev serverapi.SessionsChangedEvent
	if err := conn.ReadJSON(&ev); err != nil {
		t.Fatalf("no list event: %v", err)
	}
	return ev
}

func TestListFeedReportsChangedSessions(t *testing.T) {
	_, srv := newTestServer(t)
	const id = "20240101-000000-aaaa"
	seedSession(t, id, "origin")
	conn := dialListFeed(t, srv.URL, nil)

	for _, step := range []struct {
		name string
		do   func() (int, []byte)
		// row checks the session's row the event carries; nil wants none.
		row func(serverapi.Session) bool
	}{
		{"pin", func() (int, []byte) { return postJSON(t, srv.URL+"/v1/sessions/"+id+"/pin", nil) },
			func(row serverapi.Session) bool { return row.PinnedAt != nil }},
		{"rename", func() (int, []byte) {
			return postJSON(t, srv.URL+"/v1/sessions/"+id+"/rename", serverapi.RenameRequest{Name: "renamed"})
		}, func(row serverapi.Session) bool { return row.Name == "renamed" }},
		{"archive", func() (int, []byte) { return postJSON(t, srv.URL+"/v1/sessions/"+id+"/archive", nil) },
			func(row serverapi.Session) bool { return row.ArchivedAt != nil }},
		{"delete", func() (int, []byte) { return do(t, http.MethodDelete, srv.URL+"/v1/sessions/"+id, nil) }, nil},
	} {
		if status, body := step.do(); status >= 300 {
			t.Fatalf("%s: %d %s", step.name, status, body)
		}
		ev := nextListEvent(t, conn)
		if !slices.Contains(ev.Ids, id) {
			t.Fatalf("%s reported %v, want %s", step.name, ev.Ids, id)
		}
		i := slices.IndexFunc(ev.Sessions, func(row serverapi.Session) bool { return row.Id == id })
		switch {
		case step.row == nil && i >= 0:
			t.Fatalf("%s still carried a row: %+v", step.name, ev.Sessions[i])
		case step.row != nil && (i < 0 || !step.row(ev.Sessions[i])):
			t.Fatalf("%s carried rows %+v, want the changed one", step.name, ev.Sessions)
		}
	}
}

func TestListFeedNamesNoSessionsToARemoteOrigin(t *testing.T) {
	_, srv := newTestServer(t)
	const id = "20240101-000000-bbbb"
	seedSession(t, id, "origin")
	conn := dialListFeed(t, srv.URL, http.Header{httpheaders.UserHeader: {"someone"}})
	if status, body := postJSON(t, srv.URL+"/v1/sessions/"+id+"/pin", nil); status >= 300 {
		t.Fatalf("pin: %d %s", status, body)
	}
	if ev := nextListEvent(t, conn); len(ev.Ids) != 0 || len(ev.Sessions) != 0 {
		t.Fatalf("a remote origin was told %v, %v", ev.Ids, ev.Sessions)
	}
}

func TestListHubCoalescesAndNeverBlocks(t *testing.T) {
	var h listHub
	sub, unsubscribe := h.subscribe(false, false)
	defer unsubscribe()
	for range 1000 {
		h.notify("a", "b")
	}
	<-sub.wake
	if got := sub.take(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("take = %v", got)
	}
	select {
	case <-sub.wake:
		t.Fatal("a drained subscriber should not be woken again")
	default:
	}
}

// The platform reads the daemon's status with every listing, so a change to it is news only there.
func TestListFeedTellsThePlatformTheDaemonsStatusChanged(t *testing.T) {
	s, srv := newTestServer(t)
	platform := dialListFeed(t, srv.URL, http.Header{httpheaders.UserHeader: {"someone"}})
	window := dialListFeed(t, srv.URL, nil)
	// Both feeds subscribe before the change, which the dials above don't wait for.
	waitForListSubs(t, s, 2)

	s.lists.notifyStatus()

	if ev := nextListEvent(t, platform); len(ev.Ids) != 0 || len(ev.Sessions) != 0 {
		t.Fatalf("the platform was told %v, %v", ev.Ids, ev.Sessions)
	}
	if err := window.SetReadDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var ev serverapi.SessionsChangedEvent
	if err := window.ReadJSON(&ev); err == nil {
		t.Fatalf("a window, which reads the daemon's status itself, was told %+v", ev)
	}
}

func TestListHubTellsOnlyThePlatformOfAStatusChange(t *testing.T) {
	var h listHub
	window, unsubscribeWindow := h.subscribe(false, false)
	defer unsubscribeWindow()
	platform, unsubscribePlatform := h.subscribe(false, true)
	defer unsubscribePlatform()

	h.notifyStatus()

	<-platform.wake
	if !platform.takeStatus() || platform.takeStatus() {
		t.Fatal("the platform's feed should take the change once")
	}
	if len(platform.take()) != 0 {
		t.Fatal("a status change named sessions")
	}
	select {
	case <-window.wake:
		t.Fatal("a window's feed was woken for the daemon's status")
	default:
	}
}

func waitForListSubs(t *testing.T, s *appServer, n int) {
	t.Helper()
	testwait.For(t, fmt.Sprintf("%d list feeds to subscribe", n), func() bool {
		s.lists.mu.Lock()
		defer s.lists.mu.Unlock()
		return len(s.lists.subs) >= n
	})
}
