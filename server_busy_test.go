package code

import (
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestBusyCountsWorkAndQuestionsAskedInTheLastDay(t *testing.T) {
	now := time.Now()
	ls := &liveSession{approvals: map[string]*pendingApproval{}}
	if ls.busy(now) {
		t.Fatal("a session doing nothing is busy")
	}
	ls.turnActive = true
	if !ls.busy(now) {
		t.Fatal("a running turn isn't busy")
	}
	// A question is asked from inside the turn, which stays active until it is answered.
	for _, c := range []struct {
		name  string
		asked time.Time
		done  bool
		busy  bool
	}{
		{"asked an hour ago", now.Add(-time.Hour), false, true},
		{"asked with no time", time.Time{}, false, true},
		{"asked more than a day ago", now.Add(-25 * time.Hour), false, false},
		{"answered, the turn still running", now.Add(-time.Minute), true, true},
	} {
		ls.approvals = map[string]*pendingApproval{"a": {req: serverapi.ApprovalRequest{CreatedAt: c.asked}, answered: c.done}}
		if got := ls.busy(now); got != c.busy {
			t.Errorf("%s: busy = %v, want %v", c.name, got, c.busy)
		}
	}
	ls.turnActive = false
	ls.approvals = map[string]*pendingApproval{"a": {req: serverapi.ApprovalRequest{CreatedAt: now.Add(-25 * time.Hour)}}}
	if !ls.workingLocked() {
		t.Fatal("an old unanswered question still keeps the session from moving or being evicted")
	}
}

func TestStatusReportsBusyAndLastActivity(t *testing.T) {
	s, srv := newTestServer(t)
	status := getJSON[serverapi.Status](t, srv.URL+"/v1/status")
	if status.Busy || status.LastActivityAt.IsZero() || status.LastActivityAt.After(time.Now()) {
		t.Fatalf("a new daemon reports busy=%v since %v, want idle since it started", status.Busy, status.LastActivityAt)
	}

	hourAgo := time.Now().Add(-time.Hour)
	ls := &liveSession{
		id:         "20240101-000000-bbbb",
		server:     s,
		watchers:   map[chan serverapi.StreamEvent]struct{}{},
		approvals:  map[string]*pendingApproval{"a": {req: serverapi.ApprovalRequest{CreatedAt: time.Now()}}},
		lastActive: hourAgo,
	}
	s.mu.Lock()
	s.lastActivity = 1
	s.sessions[ls.id] = ls
	s.mu.Unlock()
	status = getJSON[serverapi.Status](t, srv.URL+"/v1/status")
	if !status.Busy {
		t.Fatal("a session waiting on its question leaves the daemon idle")
	}
	if !status.LastActivityAt.Equal(hourAgo) {
		t.Fatalf("last activity %v, want the session's %v", status.LastActivityAt, hourAgo)
	}

	ls.emitQuiet(serverapi.StreamEvent{Type: "notice", Content: "housekeeping"})
	if got := getJSON[serverapi.Status](t, srv.URL+"/v1/status").LastActivityAt; !got.Equal(hourAgo) {
		t.Fatalf("a quiet event moved the last activity to %v", got)
	}
	ls.emit(serverapi.StreamEvent{Type: "notice", Content: "work"})
	if got := getJSON[serverapi.Status](t, srv.URL+"/v1/status").LastActivityAt; time.Since(got) > time.Minute {
		t.Fatalf("an event left the last activity at %v", got)
	}

	ls.mu.Lock()
	ls.approvals = map[string]*pendingApproval{}
	ls.lastActive = hourAgo.Add(30 * time.Minute)
	ls.mu.Unlock()
	s.mu.Lock()
	s.unregisterLocked(ls)
	s.mu.Unlock()
	if got := getJSON[serverapi.Status](t, srv.URL+"/v1/status").LastActivityAt; !got.Equal(hourAgo.Add(30 * time.Minute)) {
		t.Fatalf("an evicted session's activity was lost: %v", got)
	}

	created := time.Now()
	if _, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false); err != nil {
		t.Fatal(err)
	}
	if got := getJSON[serverapi.Status](t, srv.URL+"/v1/status").LastActivityAt; got.Before(created) {
		t.Fatalf("starting a session with no prompt left the last activity at %v", got)
	}
}
