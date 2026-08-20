package agents

import (
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// The default view keeps every live session and caps idle history, preserving
// the listing's newest-first order within each group.
func TestDefaultViewKeepsLiveAndRecentIdle(t *testing.T) {
	var sessions []serverapi.Session
	sessions = append(sessions,
		serverapi.Session{Id: "run-1", Status: serverapi.SessionStatusRunning},
		serverapi.Session{Id: "appr-1", Status: serverapi.SessionStatusAwaitingApproval},
		serverapi.Session{Id: "else-1", Status: serverapi.SessionStatusLiveElsewhere},
	)
	for i := range recentIdleShown + 5 {
		sessions = append(sessions, serverapi.Session{Id: string(rune('a' + i)), Status: serverapi.SessionStatusIdle})
	}

	shown, omitted := defaultView(sessions)
	if omitted != 5 {
		t.Fatalf("omitted = %d, want 5", omitted)
	}
	if len(shown) != 3+recentIdleShown {
		t.Fatalf("shown = %d rows, want %d", len(shown), 3+recentIdleShown)
	}
	if shown[0].Id != "run-1" || shown[1].Id != "appr-1" || shown[2].Id != "else-1" {
		t.Fatalf("live sessions must lead in order, got %q %q %q", shown[0].Id, shown[1].Id, shown[2].Id)
	}
	if shown[3].Id != "a" {
		t.Fatalf("idle history must stay newest-first, got %q first", shown[3].Id)
	}

	// Nothing dropped when the store is small.
	if _, omitted := defaultView(sessions[:5]); omitted != 0 {
		t.Fatalf("small store omitted = %d, want 0", omitted)
	}
}
