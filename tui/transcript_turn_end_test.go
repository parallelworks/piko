package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestGoldenTurnEndLines(t *testing.T) {
	m := goldenFS(t)
	// UTC, so the done times don't follow the machine's time zone.
	now := time.Date(2026, 10, 14, 15, 0, 0, 0, time.UTC)
	m.cur().items = append(m.cur().items,
		newTurnEndItem(serverapi.TurnEnd{DurationMs: 194_000, EndedAt: now.Add(-50 * time.Hour)}, now),
		&userItem{text: "summarize the parser"},
		&assistantItem{rendered: RenderMarkdown("It tokenizes, then builds the tree.", m.contentWidth())},
		newTurnEndItem(serverapi.TurnEnd{DurationMs: 16_000, EndedAt: now.Add(-25 * time.Minute)}, now),
		&userItem{text: "check both packages in the background"},
		liveTurnEndItem(serverapi.TurnEnd{PendingAgents: 2}, 0, 0),
	)
	m.rebuild()
	snapshot(t, m)
}

func TestDoneAtNamesTheDayOnlyWhenItIsNotToday(t *testing.T) {
	now := time.Date(2026, 10, 14, 9, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		at   time.Time
		want string
	}{
		{at: time.Date(2026, 10, 14, 0, 5, 0, 0, time.Local), want: "12:05 AM"},
		{at: time.Date(2026, 10, 13, 23, 55, 0, 0, time.Local), want: "Tuesday 11:55 PM"},
		{at: time.Date(2026, 10, 8, 12, 25, 0, 0, time.Local), want: "Thursday 12:25 PM"},
		{at: time.Date(2026, 10, 7, 12, 25, 0, 0, time.Local), want: "Wednesday, Oct 7, 12:25 PM"},
	} {
		if got := doneAt(tc.at, now); got != tc.want {
			t.Errorf("doneAt(%v) = %q, want %q", tc.at, got, tc.want)
		}
	}
}

func TestFSTurnLineWaitsOnPendingAgents(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m.sessions[0].events = make(chan any, 1)
	next, _ := m.Update(agentTurnDoneMsg{Session: rootSessionID, TurnEnd: &serverapi.TurnEnd{DurationMs: 3_000, EndedAt: time.Now(), PendingAgents: 1}})
	m = next.(FSModel)
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "Waiting for 1 background agent to finish") {
		t.Fatalf("view lacks the waiting line:\n%s", view)
	}
}

func TestFSTurnLineNotesRunningShells(t *testing.T) {
	for _, tc := range []struct {
		name    string
		shells  int
		pending int
		note    string
	}{
		{name: "one command running", shells: 1, note: " · 1 shell still running"},
		{name: "two commands running", shells: 2, note: " · 2 shells still running"},
		{name: "none running"},
		{name: "a line waiting on an agent", shells: 1, pending: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubAgent{mode: "accept-edits", shells: make([]serverapi.Shell, tc.shells)}
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
			m.sessions[0].events = make(chan any, 1)
			next, _ := m.Update(agentTurnDoneMsg{Session: rootSessionID, TurnEnd: &serverapi.TurnEnd{DurationMs: 3_000, EndedAt: time.Now(), PendingAgents: tc.pending}})
			m = next.(FSModel)
			got := rootTranscriptText(m)
			if tc.note == "" && strings.Contains(got, "still running") || tc.note != "" && !strings.Contains(got, tc.note) {
				t.Fatalf("want the note %q:\n%s", tc.note, got)
			}
		})
	}
}

func TestFSRebuiltTranscriptNotesRunningShellsOnItsLastLine(t *testing.T) {
	ended := time.Now()
	stub := &stubAgent{mode: "accept-edits", shells: make([]serverapi.Shell, 1)}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.seedHistory([]HistoryItem{
		{Kind: "turn_end", TurnEnd: &serverapi.TurnEnd{DurationMs: 1_000, EndedAt: ended}},
		{Kind: "turn_end", TurnEnd: &serverapi.TurnEnd{DurationMs: 2_000, EndedAt: ended}},
	})
	text := rootTranscriptText(m)
	last := text[strings.LastIndex(text, "✻"):]
	if strings.Count(text, "still running") != 1 || !strings.Contains(last, "for 2s") || !strings.Contains(last, " · 1 shell still running") {
		t.Fatalf("want the note on the last line alone:\n%s", text)
	}
}

func TestFSTurnLineLandsOnMainWhileAChildIsViewed(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.sessions[0].events = make(chan any, 1)
	m.switchSession(1)

	next, _ := m.Update(agentTurnDoneMsg{Session: rootSessionID, TurnEnd: &serverapi.TurnEnd{DurationMs: 1_000, EndedAt: time.Now()}})
	m = next.(FSModel)
	if !slices.ContainsFunc(m.sessions[0].items, isTurnEnd) {
		t.Fatal("main's turn ended while a child was viewed, and its line went nowhere")
	}
	if slices.ContainsFunc(child.items, isTurnEnd) {
		t.Fatal("main's line landed in the viewed child's transcript")
	}
}

func TestFSFailedTurnEndsWithItsLineAfterTheError(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.sessions[0].events = make(chan any, 1)
	ended := &serverapi.TurnEnd{DurationMs: 1_000, EndedAt: time.Now()}
	next, _ := m.Update(agentErrorMsg{Session: rootSessionID, Err: errors.New("model unavailable"), TurnEnd: ended})
	m = next.(FSModel)
	items := m.sessions[0].items
	if len(items) < 2 || !hasNotice(items[len(items)-2:len(items)-1], "Agent error: model unavailable") || !isTurnEnd(items[len(items)-1]) {
		t.Fatalf("items end %#v, want the error then the turn's line", items[max(len(items)-2, 0):])
	}
	stub.convHistory = []HistoryItem{
		{Kind: "error", Text: "model unavailable"},
		{Kind: "turn_end", TurnEnd: ended},
	}
	m.reseedFromHistory(m.cur())
	if text := rootTranscriptText(m); strings.Count(text, "Agent error: model unavailable") != 1 {
		t.Fatalf("want one persisted error after reseeding:\n%s", text)
	}
}

func TestFSTransportErrorSurvivesHistoryReseed(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.sessions[0].events = make(chan any, 1)
	next, _ := m.Update(agentErrorMsg{Session: rootSessionID, Err: errors.New("stream reset")})
	m = next.(FSModel)
	m.reseedFromHistory(m.cur())
	if text := rootTranscriptText(m); strings.Count(text, "Agent error: stream reset") != 1 {
		t.Fatalf("want one local transport error after reseeding:\n%s", text)
	}
}

func isTurnEnd(it transcriptItem) bool {
	_, ok := it.(*turnEndItem)
	return ok
}

func TestFSRebuiltWaitShowsOnlyTheWaitStillUnderWay(t *testing.T) {
	ended := time.Now()
	history := []HistoryItem{
		{Kind: "turn_end", TurnEnd: &serverapi.TurnEnd{DurationMs: 1_000, EndedAt: ended, PendingAgents: 2}},
		{Kind: "turn_end", TurnEnd: &serverapi.TurnEnd{DurationMs: 9_000, EndedAt: ended}},
		{Kind: "turn_end", TurnEnd: &serverapi.TurnEnd{DurationMs: 2_000, EndedAt: ended, PendingAgents: 1}},
	}
	for _, tc := range []struct {
		name     string
		agentRun bool
		want     string
		waits    int
	}{
		{name: "an agent still running", agentRun: true, want: "Waiting for 1 background agent to finish", waits: 1},
		{name: "every agent done", want: "for 2s · done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
			if tc.agentRun {
				child := &agentSession{id: "task-3", name: "lint", agent: &stubAgent{mode: "accept-edits"}, taskRunning: true, background: true}
				m.sessions = append(m.sessions, child)
				m.sessionByID["task-3"] = child
			}
			m.seedHistory(history)
			m.rebuild()
			view := ansi.Strip(m.View().Content)
			if !strings.Contains(view, tc.want) || strings.Count(view, "Waiting for") != tc.waits {
				t.Fatalf("want %q and %d waiting lines:\n%s", tc.want, tc.waits, view)
			}
		})
	}
}

func TestFSTurnLineAfterAReseedIsNotDoubled(t *testing.T) {
	line := serverapi.TurnEnd{DurationMs: 2_000, EndedAt: time.Now()}
	stub := &stubAgent{mode: "accept-edits", convHistory: []HistoryItem{{Kind: "user", Text: "hi"}, {Kind: "assistant", Text: "hello"}, {Kind: "turn_end", TurnEnd: &line}}}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.sessions[0].events = make(chan any, 1)
	m.sessions[0].historyStale = true

	next, _ := m.Update(agentTurnDoneMsg{Session: rootSessionID, TurnEnd: &line})
	m = next.(FSModel)
	n := 0
	for _, it := range m.sessions[0].items {
		if isTurnEnd(it) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("transcript has %d turn lines, want 1", n)
	}
}
