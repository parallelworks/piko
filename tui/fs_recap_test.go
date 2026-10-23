package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestRecapWaitsForTheTurnOrJustPastTheBlur(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		turnEnded time.Duration
		want      time.Duration
	}{
		{name: "the terminal left as the turn ended", turnEnded: 0, want: recapAfterTurn},
		{name: "left long after the turn", turnEnded: -time.Hour, want: recapAfterBlur},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := recapWait(now.Add(tc.turnEnded), now, now); got != tc.want {
				t.Fatalf("recapWait = %v, want %v", got, tc.want)
			}
		})
	}
}

func updated(m FSModel, msg tea.Msg) (FSModel, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(FSModel), cmd
}

func TestFSRecapIsAskedForOnlyWhileTheUserIsAway(t *testing.T) {
	ended := &serverapi.TurnEnd{DurationMs: 1_000, EndedAt: time.Now()}
	failed := errors.New("model unavailable")
	for _, tc := range []struct {
		name string
		off  bool
		// before runs between the blur and the timer firing.
		before func(m FSModel) FSModel
		turn   tea.Msg
		want   bool
	}{
		{name: "away after a turn", want: true},
		{name: "recaps turned off", off: true},
		{name: "recaps turned off while away", before: func(m FSModel) FSModel {
			m, _ = updated(m, recapSettingMsg{on: false})
			return m
		}},
		{name: "after a failed turn", turn: agentErrorMsg{Session: rootSessionID, Err: failed, TurnEnd: ended}, want: true},
		{name: "after a stopped turn", turn: agentErrorMsg{Session: rootSessionID, Err: failed, Interrupted: true}},
		{name: "after a child's turn", turn: agentTurnDoneMsg{Session: "task-1", TurnEnd: ended}},
		{name: "back before the timer", before: func(m FSModel) FSModel {
			m, _ = updated(m, tea.FocusMsg{})
			return m
		}},
		{name: "a key pressed while away", before: func(m FSModel) FSModel {
			m, _ = updated(m, tea.KeyPressMsg{Code: tea.KeyRight})
			return m
		}},
		{name: "a draft in the input", before: func(m FSModel) FSModel {
			m.composer.textarea.SetValue("half a thought")
			return m
		}},
		{name: "a draft in main while a child is viewed", before: func(m FSModel) FSModel {
			m.composer.textarea.SetValue("half a thought")
			m.switchSession(1)
			return m
		}},
		{name: "a draft that went back into the input and was cleared", want: true, before: func(m FSModel) FSModel {
			m.composer.textarea.SetValue("half a thought")
			m.switchSession(1)
			m.switchSession(0)
			m.composer.textarea.SetValue("")
			return m
		}},
		{name: "a turn running", before: func(m FSModel) FSModel {
			m.sessions[0].openTurn(make(chan any, 1))
			return m
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubAgent{mode: "accept-edits", recapOff: tc.off}
			m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
			child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}, events: make(chan any, 1)}
			m.sessions = append(m.sessions, child)
			m.sessionByID["task-1"] = child
			turn := tc.turn
			if turn == nil {
				turn = agentTurnDoneMsg{Session: rootSessionID, TurnEnd: ended}
			}
			if done, ok := turn.(agentTurnDoneMsg); !ok || done.Session == rootSessionID {
				m.sessions[0].events = make(chan any, 1)
			}
			m, _ = updated(m, turn)
			m, timer := updated(m, tea.BlurMsg{})
			gen := m.recap.gen
			if tc.before != nil {
				m = tc.before(m)
			}
			// The timer is what delivers recapDueMsg; none armed means none arrives.
			if timer != nil {
				var request tea.Cmd
				m, request = updated(m, recapDueMsg{gen: gen})
				if request != nil {
					request()
				}
			}
			if got := stub.recapCtx != nil; got != tc.want {
				t.Fatalf("asked for a recap: %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFSReportsFocusOnlyWithRecapsOn(t *testing.T) {
	for _, off := range []bool{false, true} {
		m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits", recapOff: off}}), 80, 24)
		if got := m.View().ReportFocus; got == off {
			t.Errorf("with recaps off %v, focus reported: %v", off, got)
		}
	}
}

func TestFSComingBackKeepsTheRecapAndTurningItOffStopsIt(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
	m.sessions[0].events = make(chan any, 1)
	m, _ = updated(m, agentTurnDoneMsg{Session: rootSessionID, TurnEnd: &serverapi.TurnEnd{DurationMs: 1_000, EndedAt: time.Now()}})
	m, _ = updated(m, tea.BlurMsg{})
	m, request := updated(m, recapDueMsg{gen: m.recap.gen})
	request()
	asked := stub.recapCtx

	m, _ = updated(m, tea.FocusMsg{})
	m, _ = updated(m, tea.BlurMsg{})
	m, again := updated(m, recapDueMsg{gen: m.recap.gen})
	if again == nil {
		t.Fatal("leaving again asked for no recap")
	}
	again()
	if asked.Err() != nil {
		t.Fatal("coming back stopped the recap being written")
	}
	updated(m, recapSettingMsg{on: false})
	if asked.Err() == nil {
		t.Fatal("turning recaps off left the recap being written")
	}
}

func TestGoldenRecap(t *testing.T) {
	m := goldenFS(t)
	m.seedHistory([]HistoryItem{
		{Kind: "user", Text: "add a session recap"},
		{Kind: "assistant", Text: "Done: the daemon writes it and the TUI draws it."},
		{Kind: "recap", Text: "Adding a session recap to pw code; next, run the tests."},
		{Kind: "user", Text: "now the setting"},
	})
	m, _ = updated(m, RecapMsg{Text: "Adding a session recap and its /settings row to pw code, so a returning user sees where things stand; next, add the row and run the TUI tests."})
	snapshot(t, m)
}

func TestFSOnlyAWindowsFirstRecapsSayHowToTurnThemOff(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	for range recapHinted + 1 {
		m, _ = updated(m, RecapMsg{Text: "recap"})
	}
	text := rootTranscriptText(m)
	if strings.Count(text, "※ recap:") != recapHinted+1 || strings.Count(text, strings.TrimSpace(recapHint)) != recapHinted {
		t.Fatalf("want %d recaps, only the first %d saying how to turn them off:\n%s", recapHinted+1, recapHinted, text)
	}
}

func TestFSRecapLandsInMainWhileAChildIsViewed(t *testing.T) {
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{mode: "accept-edits"}}), 80, 24)
	child := &agentSession{id: "task-1", name: "scan", agent: &stubAgent{mode: "accept-edits"}}
	m.sessions = append(m.sessions, child)
	m.sessionByID["task-1"] = child
	m.switchSession(1)
	m, _ = updated(m, RecapMsg{Text: "recap"})
	if !strings.Contains(rootTranscriptText(m), "※ recap:") || len(child.items) != 0 {
		t.Fatalf("want the recap in main, not the viewed child's %d items:\n%s", len(child.items), rootTranscriptText(m))
	}
}
