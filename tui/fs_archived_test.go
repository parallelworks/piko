package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// archivedAt is 2:41 PM today, so the notice reads the same whenever the test runs.
func archivedAt() time.Time {
	now := time.Now()
	return time.Date(now.Year(), now.Month(), now.Day(), 14, 41, 0, 0, time.Local)
}

func TestGoldenArchived(t *testing.T) {
	m, _ := updated(goldenFS(t), SessionArchivedMsg{At: archivedAt(), Remote: true})
	snapshot(t, m)
}

// Archiving shuts the session down and closes the feed before its turn's end
// event, so the window ends the turn itself and hands back what waited on it.
func TestFSArchiveEndsTheRunningTurn(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m, _ = updated(m, TurnStartedMsg{Session: rootSessionID, Events: make(chan any), Cancel: func() {}})
	m.cur().queued = []string{"then run the tests"}

	m, _ = updated(m, SessionArchivedMsg{At: archivedAt()})
	if m.cur().phase() != phaseIdle {
		t.Fatalf("phase = %v, want the archived turn ended", m.cur().phase())
	}
	if got := m.composer.value(); got != "then run the tests" {
		t.Errorf("input = %q, want the queued message back", got)
	}
	want := "⏹ Archived from another terminal at 2:41 PM, which stopped what was running. Nothing runs in this session until it's restored."
	if !hasNotice(m.sessions[0].items, want) {
		t.Errorf("transcript lacks %q:\n%s", want, rootTranscriptText(m))
	}

	m, _ = updated(m, SessionArchivedMsg{At: archivedAt()})
	if n := strings.Count(rootTranscriptText(m), "⏹ Archived"); n != 1 {
		t.Errorf("the redial's archive was told %d times, want once", n)
	}
}

func TestFSArchiveByTheAgentSaysSo(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m, _ = updated(m, SessionArchivedMsg{At: archivedAt(), Agent: true})
	want := "⏹ Archived by the agent at 2:41 PM. Nothing runs in this session until it's restored."
	if !hasNotice(m.sessions[0].items, want) {
		t.Errorf("transcript lacks %q:\n%s", want, rootTranscriptText(m))
	}
}

func TestFSSendingRestoresAnArchivedSession(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m, _ = updated(m, SessionArchivedMsg{At: archivedAt(), Remote: true})
	if !strings.Contains(footerText(m), "⏹ archived (sending a message restores it)") {
		t.Fatalf("footer does not say the session is archived:\n%s", footerText(m))
	}

	m.composer.textarea.SetValue("keep going")
	next, cmd := m.submitComposer()
	m = next.(FSModel)
	if len(stub.turnPrompts) != 0 || m.composer.value() != "keep going" {
		t.Fatalf("sent %v with %q left in the input before the restore landed", stub.turnPrompts, m.composer.value())
	}
	if !strings.Contains(footerText(m), "⏹ restoring…") {
		t.Errorf("footer does not say the session is restoring:\n%s", footerText(m))
	}
	// Enter again while the restore runs must not start a second one.
	if _, again := m.submitComposer(); again != nil {
		t.Error("a second enter started another restore")
	}

	msgs := collectCmdMsgs(cmd)
	if !slices.Equal(stub.centerActions, []string{"restore"}) || len(msgs) != 1 {
		t.Fatalf("actions = %v, msgs = %v; want one restore", stub.centerActions, msgs)
	}
	// The restore's own echo lands first and must not read as one from elsewhere.
	m, _ = updated(m, SessionRestoredMsg{})
	m, cmd = updated(m, msgs[0])
	collectCmdMsgs(cmd)
	if m.archived || !slices.Equal(stub.turnPrompts, []string{"keep going"}) {
		t.Fatalf("archived = %v, turns = %v; want the message sent once restored", m.archived, stub.turnPrompts)
	}
	if strings.Contains(rootTranscriptText(m), "Restored from") {
		t.Errorf("the window's own restore was announced as another's:\n%s", rootTranscriptText(m))
	}
}

func TestFSFailedRestoreKeepsTheMessage(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", restoreErr: errors.New("daemon unreachable")}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m, _ = updated(m, SessionArchivedMsg{At: archivedAt()})
	m.composer.textarea.SetValue("keep going")
	next, cmd := m.submitComposer()
	m, _ = updated(next.(FSModel), collectCmdMsgs(cmd)[0])
	if !m.archived || m.restoring || len(stub.turnPrompts) != 0 || m.composer.value() != "keep going" {
		t.Fatalf("archived=%v restoring=%v turns=%v input=%q; want still archived with the message kept", m.archived, m.restoring, stub.turnPrompts, m.composer.value())
	}
	if !hasNotice(m.sessions[0].items, "Could not restore this session: daemon unreachable") {
		t.Errorf("no notice of the failed restore:\n%s", rootTranscriptText(m))
	}
}

// Leaving with /agents, /resume or /archive keeps the session archived; any other command needs it hosted, so it restores first.
func TestFSOnlyLeavingKeepsAnArchivedSessionArchived(t *testing.T) {
	for _, tc := range []struct {
		text    string
		restore bool
	}{
		{"/resume", false},
		{"/agents", false},
		{"/archive", false},
		{"/version", true},
		{"!git status", true},
		{"/Users/me/app crashes on start", true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			stub := &stubAgent{mode: "accept-edits"}
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
			m, _ = updated(m, SessionArchivedMsg{At: archivedAt()})
			m.composer.textarea.SetValue(tc.text)
			next, cmd := m.submitComposer()
			m = next.(FSModel)
			if m.restoring != tc.restore {
				t.Fatalf("restoring = %v, want %v", m.restoring, tc.restore)
			}
			if tc.restore {
				collectCmdMsgs(cmd)
				if !slices.Equal(stub.centerActions, []string{"restore"}) || m.composer.value() != tc.text {
					t.Fatalf("actions = %v, input = %q; want a restore with the input kept", stub.centerActions, m.composer.value())
				}
			}
		})
	}
}

// A restore elsewhere only unarchives, so the window hosts the session again for what it sends next.
func TestFSRestoreFromElsewhereClearsTheArchive(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m, _ = updated(m, SessionArchivedMsg{At: archivedAt()})
	m, cmd := updated(m, SessionRestoredMsg{Remote: true})
	if m.archived || !hasNotice(m.sessions[0].items, "Restored from the web.") {
		t.Fatalf("archived = %v; want it restored and said so:\n%s", m.archived, rootTranscriptText(m))
	}
	if strings.Contains(footerText(m), "archived") {
		t.Errorf("footer still says archived:\n%s", footerText(m))
	}
	msgs := collectCmdMsgs(cmd)
	if !slices.Equal(stub.centerActions, []string{"restore"}) || len(msgs) != 1 {
		t.Fatalf("actions = %v, msgs = %v; want the session reopened", stub.centerActions, msgs)
	}
	m, _ = updated(m, msgs[0])
	if len(stub.turnPrompts) != 0 {
		t.Errorf("reopening sent %v", stub.turnPrompts)
	}
}

// Every agent's waiting messages come back, a subagent's draft too: the archive killed what would run them.
func TestFSArchiveHandsBackEveryAgentsPendingText(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}, queued: []string{"child queued"}, draft: "child draft"}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.sessions[0].queued = []string{"main queued"}

	m, _ = updated(m, SessionArchivedMsg{At: archivedAt()})
	if got, want := m.composer.value(), "main queued\nchild queued\nchild draft"; got != want {
		t.Fatalf("input = %q, want %q", got, want)
	}
	if len(child.queued) != 0 || child.draft != "" {
		t.Errorf("the subagent kept queued %v and draft %q", child.queued, child.draft)
	}
}

// A late frame from a session the window has since left must not mark the new one archived.
func TestFSArchiveOfAnotherSessionIsIgnored(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	m, _ = updated(m, SessionArchivedMsg{Session: "20240101-000000-left", At: archivedAt()})
	if m.archived {
		t.Fatal("an archive of the session the window left marked this one archived")
	}
}
