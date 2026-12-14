package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/serverapi"
)

var (
	setupEnter = tea.KeyPressMsg{Code: tea.KeyEnter}
	setupEsc   = tea.KeyPressMsg{Code: tea.KeyEscape}
)

func setupView(s *remoteSetupSurface) string { return ansi.Strip(s.view(100, 30)) }

// Enter through every question lands on the recommended setup: the web may start sessions, new sessions open to it,
// and web sessions run up to auto. Each answer is saved as it is given, and the summary reads them back.
func TestRemoteSetupEnterThroughTurnsRemoteControlOn(t *testing.T) {
	svc := &stubSettings{remote: RemoteControlStatus{Ceiling: "accept-edits"}}
	s := newRemoteSetupSurface(svc)

	v := setupView(s)
	for _, want := range []string{"Set up remote control · 1 of 4", "Let the web app start sessions on this machine?", "No (current)", "esc stop"} {
		if !strings.Contains(v, want) {
			t.Errorf("first question is missing %q:\n%s", want, v)
		}
	}
	if res, _ := s.update(setupEnter); res.close {
		t.Fatal("the setup closed after its first question")
	}
	if !svc.remote.RemoteStart {
		t.Fatal("Yes to the first question did not allow remote session start")
	}

	if v := setupView(s); !strings.Contains(v, "2 of 4") || !strings.Contains(v, "Open new sessions to the web app?") {
		t.Fatalf("second question not shown:\n%s", v)
	}
	s.update(setupEnter)
	if !svc.remote.NewSessions {
		t.Fatal("Yes to the second question did not open new sessions")
	}

	v = setupView(s)
	if !strings.Contains(v, "accept-edits (current)") {
		t.Errorf("the saved ceiling is not marked:\n%s", v)
	}
	if line := lineWith(v, "auto"); !strings.Contains(line, pickerPointer) {
		t.Errorf("the ceiling question does not start on auto:\n%s", v)
	}
	if res, _ := s.update(setupEnter); res.close || svc.remote.Ceiling != "auto" {
		t.Fatalf("enter on the ceiling: close %v, ceiling %q", res.close, svc.remote.Ceiling)
	}
	v = setupView(s)
	for _, want := range []string{"4 of 4", "Open existing sessions to the web app?", "archived", "/rc off"} {
		if !strings.Contains(v, want) {
			t.Errorf("last question is missing %q:\n%s", want, v)
		}
	}
	if strings.Contains(v, "(current)") || !strings.Contains(lineWith(v, "2. No"), pickerPointer) {
		t.Fatalf("one-time choice must start on No without a saved preference:\n%s", v)
	}
	res, cmd := s.update(setupEnter)
	if !res.close || cmd != nil {
		t.Fatalf("enter on No must finish without opening sessions: %+v", res)
	}
	notice, ok := res.intent.(noticeMsg)
	if !ok {
		t.Fatalf("the setup ended without a summary: %#v", res.intent)
	}
	for _, want := range []string{"Allow remote session start       on", "Remote control for new sessions  on", "Remote permission ceiling        auto", "/rc opens it"} {
		if !strings.Contains(notice.text, want) {
			t.Errorf("summary is missing %q:\n%s", want, notice.text)
		}
	}
}

func TestRemoteSetupTakesNumberedAnswers(t *testing.T) {
	svc := &stubSettings{remote: RemoteControlStatus{RemoteStart: true, NewSessions: true, Ceiling: "auto"}}
	s := newRemoteSetupSurface(svc)
	s.update(tea.KeyPressMsg{Code: '2', Text: "2"})
	s.update(tea.KeyPressMsg{Code: '2', Text: "2"})
	s.update(tea.KeyPressMsg{Code: '4', Text: "4"})
	if svc.remote.RemoteStart || svc.remote.NewSessions || svc.remote.Ceiling != "bypass-permissions" {
		t.Fatalf("numbered answers saved %+v", svc.remote)
	}
}

func TestRemoteSetupOpensExistingOnlyOnYes(t *testing.T) {
	for _, tt := range []struct {
		name   string
		result serverapi.EnableExistingResult
		err    error
		want   string
	}{
		{"success", serverapi.EnableExistingResult{Enabled: 1}, nil, "Opened 1 session to the web app."},
		{"partial", serverapi.EnableExistingResult{Enabled: 2, Skipped: 1}, nil, "Opened 2 sessions to the web app. Skipped 1 session."},
		{"none", serverapi.EnableExistingResult{}, nil, "No additional sessions to open."},
		{"failure", serverapi.EnableExistingResult{}, errors.New("daemon offline"), "Could not open existing sessions: daemon offline"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			svc := &stubSettings{enableExisting: func() (serverapi.EnableExistingResult, error) {
				calls++
				return tt.result, tt.err
			}}
			s := newRemoteSetupSurface(svc)
			s.update(setupEnter)
			s.update(tea.KeyPressMsg{Code: '2', Text: "2"}) // Leave new sessions off.
			s.update(setupEnter)
			res, cmd := s.update(tea.KeyPressMsg{Code: '1', Text: "1"})
			if !res.close || cmd == nil || calls != 0 {
				t.Fatal("Yes should close setup and schedule the one-time action")
			}
			notice, ok := cmd().(noticeMsg)
			if !ok || !strings.Contains(notice.text, tt.want) || calls != 1 || svc.remote.NewSessions {
				t.Fatalf("result %q, calls %d, settings %+v", notice.text, calls, svc.remote)
			}
		})
	}
}

// Esc stops the setup where it is: what was answered stays saved, and the rest stays as it was.
func TestRemoteSetupEscKeepsTheAnswersSoFar(t *testing.T) {
	svc := &stubSettings{remote: RemoteControlStatus{Ceiling: "read-only"}}
	s := newRemoteSetupSurface(svc)
	res, _ := s.update(setupEsc)
	if notice, _ := res.intent.(noticeMsg); !res.close || !strings.Contains(notice.text, "Nothing changed") {
		t.Fatalf("esc before any answer: %#v", res)
	}

	s = newRemoteSetupSurface(svc)
	s.update(setupEnter)
	res, _ = s.update(setupEsc)
	if notice, _ := res.intent.(noticeMsg); !res.close || !strings.Contains(notice.text, "answers you chose are saved") {
		t.Fatalf("esc after an answer: %#v", res)
	}
	if !svc.remote.RemoteStart || svc.remote.NewSessions || svc.remote.Ceiling != "read-only" {
		t.Fatalf("esc changed the unanswered settings: %+v", svc.remote)
	}

	s = newRemoteSetupSurface(svc)
	for range 3 {
		s.update(setupEnter)
	}
	res, cmd := s.update(setupEsc)
	if !res.close || cmd != nil || !svc.remote.NewSessions || svc.remote.Ceiling != "auto" {
		t.Fatalf("esc on the last question should keep settings without opening sessions: %+v", svc.remote)
	}
}

func TestFSRemoteSetupOpensTheQuestions(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := sizedFS(t, NewFullscreenModel(Config{Agent: stub, Commands: aliasedCommands}), 100, 40)
	mm, _ := m.submitMessage("/rc setup")
	m = mm.(FSModel)
	if _, ok := m.host.owner().(*remoteSetupSurface); !ok {
		t.Fatalf("/rc setup opened %T", m.host.owner())
	}

	managed := &stubAgent{mode: "accept-edits", remoteManaged: true}
	m = sizedFS(t, NewFullscreenModel(Config{Agent: managed, Commands: aliasedCommands}), 100, 40)
	mm, _ = m.submitMessage("/rc setup")
	m = mm.(FSModel)
	if m.host.owner() != nil {
		t.Fatalf("/rc setup opened %T on a managed machine", m.host.owner())
	}
	m.relayout()
	if v := m.View().Content; !strings.Contains(ansi.Strip(v), "administrator sets remote control") {
		t.Errorf("a managed machine must say why /rc setup can't change it:\n%s", v)
	}
}

func lineWith(view, text string) string {
	for line := range strings.SplitSeq(view, "\n") {
		if strings.Contains(line, text) {
			return line
		}
	}
	return ""
}
