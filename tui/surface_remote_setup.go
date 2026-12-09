package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

// remoteSetupSteps are /rc setup's questions: remote session start, remote control for new sessions, and the ceiling.
const remoteSetupSteps = 3

const remoteSetupHint = "↑/↓ choose · enter select · esc stop"

const msgRemoteManaged = "This machine's administrator sets remote control, so /rc setup can't change it here."

// remoteSetupAnswer is an intent to save one answer to /rc setup.
type remoteSetupAnswer struct{ apply func(SettingsService) }

// remoteSetupSurface is /rc setup: the machine-wide remote control settings asked one at a time, each saved once answered.
type remoteSetupSurface struct {
	choiceSurface
	svc  SettingsService
	step int
}

func newRemoteSetupSurface(svc SettingsService) *remoteSetupSurface {
	s := &remoteSetupSurface{svc: svc}
	s.ask()
	return s
}

// ask shows the current step's question, marking the saved answer and starting on the recommended one.
func (s *remoteSetupSurface) ask() {
	rc := s.svc.RemoteControlStatus()
	q := choiceSurface{
		title: fmt.Sprintf("Set up remote control · %d of %d", s.step+1, remoteSetupSteps),
		hint:  remoteSetupHint,
	}
	switch s.step {
	case 0:
		q.subject = "Let the web app start sessions on this machine?"
		q.prompt = "On the pw code page you pick this machine and a directory, and the session runs here as you."
		q.options = yesNoOptions(rc.RemoteStart, "Start sessions here from the web", "Only sessions you open here show on the web", SettingsService.SetRemoteStart)
	case 1:
		q.subject = "Open new sessions to the web app?"
		q.prompt = "Each session you start in a terminal here shows up on the web, where you can follow it and answer what it asks."
		q.options = yesNoOptions(rc.NewSessions, "Every new session shows on the web", "Open one at a time with /rc", SettingsService.SetRemoteControlNewSessions)
	default:
		q.subject = "What may sessions driven from the web do?"
		q.prompt = "The most the web app may let a session do here. pw code in a terminal isn't limited by it."
		q.options, q.cursor = ceilingOptions(rc.Ceiling)
	}
	s.choiceSurface = q
}

func yesNoOptions(current bool, yes, no string, set func(SettingsService, bool)) []choiceOption {
	return []choiceOption{
		{label: currentLabel("Yes", current), description: yes, intent: remoteSetupAnswer{func(svc SettingsService) { set(svc, true) }}},
		{label: currentLabel("No", !current), description: no, intent: remoteSetupAnswer{func(svc SettingsService) { set(svc, false) }}},
	}
}

// remoteCeilings are the ceilings /rc setup offers, least first; plan stays a /settings choice.
var remoteCeilings = []struct {
	mode permissions.Mode
	does string
}{
	{permissions.ModeReadOnly, "Read and search; nothing changes"},
	{permissions.ModeAcceptEdits, "Edit files; ask before each command"},
	{permissions.ModeAuto, "Edit files and run commands; a reviewer answers what would ask you"},
	{permissions.ModeBypass, "Run anything without asking"},
}

// ceilingOptions starts on the default ceiling, whatever is saved, so enter through the setup lands there.
func ceilingOptions(current string) ([]choiceOption, int) {
	options := make([]choiceOption, len(remoteCeilings))
	cursor := 0
	for i, c := range remoteCeilings {
		mode := c.mode.String()
		options[i] = choiceOption{
			label:       currentLabel(mode, mode == current),
			description: c.does,
			intent:      remoteSetupAnswer{func(svc SettingsService) { svc.SetRemoteCeiling(mode) }},
		}
		if c.mode == permissions.DefaultRemoteCeiling {
			cursor = i
		}
	}
	return options, cursor
}

func currentLabel(label string, current bool) string {
	if current {
		return label + " (current)"
	}
	return label
}

func (s *remoteSetupSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	res, cmd := s.choiceSurface.update(msg)
	if !res.close {
		return res, cmd
	}
	answer, ok := res.intent.(remoteSetupAnswer)
	if !ok {
		return surfaceResult{close: true, intent: noticeMsg{text: s.stopped(), style: dimStyle}}, nil
	}
	answer.apply(s.svc)
	if s.step++; s.step < remoteSetupSteps {
		s.ask()
		return surfaceResult{}, nil
	}
	return surfaceResult{close: true, intent: noticeMsg{text: remoteSetupSummary(s.svc.RemoteControlStatus()), style: dimStyle}}, nil
}

func (s *remoteSetupSurface) stopped() string {
	if s.step > 0 {
		return "Stopped /rc setup. The answers you chose are saved."
	}
	return "Stopped /rc setup. Nothing changed."
}

// remoteSetupSummary reads the settings back under their /settings names, so a save that failed shows as it stands.
func remoteSetupSummary(rc RemoteControlStatus) string {
	var b strings.Builder
	b.WriteString("Remote control on this machine:\n")
	fmt.Fprintf(&b, "  Allow remote session start       %s\n", boolOnOff(rc.RemoteStart))
	fmt.Fprintf(&b, "  Remote control for new sessions  %s\n", boolOnOff(rc.NewSessions))
	fmt.Fprintf(&b, "  Remote permission ceiling        %s\n", rc.Ceiling)
	if rc.RemoteStart {
		b.WriteString("It shows up on the pw code page on the web within a few seconds.\n")
	}
	if rc.NewSessions && !rc.Enabled {
		b.WriteString("This session is not open to the web yet; /rc opens it.\n")
	}
	b.WriteString("Run /rc setup again, or /settings, to change these.")
	return b.String()
}
