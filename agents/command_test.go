package agents

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

func TestDefaultViewLeavesOutArchived(t *testing.T) {
	now := time.Now()
	sessions := []serverapi.Session{
		{Id: "kept", Status: serverapi.SessionStatusIdle, UpdatedAt: now},
		{Id: "archived", Status: serverapi.SessionStatusIdle, ArchivedAt: &now},
	}
	shown, omitted := defaultView(sessions)
	if len(shown) != 1 || shown[0].Id != "kept" || omitted != 1 {
		t.Fatalf("shown = %+v, omitted %d", shown, omitted)
	}
	if got := renderStatus(sessions[1]); got != "archived" {
		t.Errorf("archived status = %q", got)
	}
}

// The ladder itself is covered in the tui package; this is the listing wiring
// into it, and the placeholder it adds for a session with nothing to show.
func TestTitleUsesTheSharedLabelLadder(t *testing.T) {
	if got := title(serverapi.Session{AutoName: "Generated", Preview: "opener"}); got != "Generated" {
		t.Errorf("title = %q, want the generated label", got)
	}
	if got := title(serverapi.Session{}); got != "(empty session)" {
		t.Errorf("title = %q, want the placeholder", got)
	}
}

// A generated label can be written in any language the user writes in.
func TestTitleTruncatesWithoutSplittingRunes(t *testing.T) {
	long := strings.Repeat("日", 80)
	got := title(serverapi.Session{AutoName: long})
	if !utf8.ValidString(got) {
		t.Fatalf("title = %q, which is not valid UTF-8", got)
	}
	if want := strings.Repeat("日", 57) + "..."; got != want {
		t.Errorf("title = %q, want the first 57 runes plus an ellipsis", got)
	}
}
