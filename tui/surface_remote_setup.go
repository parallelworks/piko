package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/parallelworks/piko/internal/permissions"
)

// Three settings followed by a one-time choice for saved sessions.
const remoteSetupSteps = 4

const remoteSetupHint = "↑/↓ choose · enter select · esc stop"

const msgRemoteManaged = "This machine's administrator sets remote control, so /rc setup can't change it here."

// remoteSetupAnswer is an intent to save one answer to /rc setup.
type remoteSetupAnswer struct{ apply func(SettingsService) }

// The last answer runs once and is never saved as a preference.
type existingSessionsAnswer bool

// remoteSetupSurface asks about each remote control setting before offering to open saved sessions.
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
		q.prompt = "On the piko page you pick this machine and a directory, and the session runs here as you."
		q.options = yesNoOptions(rc.RemoteStart, "Start sessions here from the web", "Only sessions you open here show on the web", SettingsService.SetRemoteStart)
	case 1:
		q.subject = "Open new sessions to the web app?"
		q.prompt = "Each session you start in a terminal here shows up on the web, where you can follow it and answer what it asks."
		q.options = yesNoOptions(rc.NewSessions, "Every new session shows on the web", "Open one at a time with /rc", SettingsService.SetRemoteControlNewSessions)
	case 2:
		q.subject = "What may sessions driven from the web do?"
		q.prompt = "The most the web app may let a session do here. piko in a terminal isn't limited by it."
		q.options, q.cursor = ceilingOptions(rc.Ceiling)
	case 3:
		q.subject = "Open existing sessions to the web app?"
		q.prompt = "This includes saved conversations in every workspace on this machine, even archived sessions and ones you closed with /rc off."
		q.options = []choiceOption{
			{label: "Yes", description: "Open saved sessions now", intent: existingSessionsAnswer(true)},
			{label: "No", description: "Leave existing sessions as they are", intent: existingSessionsAnswer(false)},
		}
		q.cursor = 1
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
	switch answer := res.intent.(type) {
	case remoteSetupAnswer:
		answer.apply(s.svc)
		s.step++
		s.ask()
		return surfaceResult{}, nil
	case existingSessionsAnswer:
		if answer {
			cmd = openExistingSessions(s.svc)
		}
		summary := remoteSetupSummary(s.svc.RemoteControlStatus(), bool(answer))
		return surfaceResult{close: true, intent: noticeMsg{text: summary, style: dimStyle}}, cmd
	default:
		return surfaceResult{close: true, intent: noticeMsg{text: s.stopped(), style: dimStyle}}, nil
	}
}

func openExistingSessions(svc SettingsService) tea.Cmd {
	// Read on the event loop: a theme switch rewrites dimStyle there while the command runs.
	dim := dimStyle
	return func() tea.Msg {
		result, err := svc.EnableExistingRemoteControl()
		if err != nil {
			return noticeMsg{text: "Could not open existing sessions: " + err.Error(), style: errorStyle}
		}
		text := "No additional sessions to open."
		if result.Enabled > 0 || result.Skipped > 0 {
			text = "Opened " + plural(result.Enabled, "session") + " to the web app."
		}
		if result.Skipped > 0 {
			text += " Skipped " + plural(result.Skipped, "session") + ". Run /rc setup again to retry."
		}
		return noticeMsg{text: text, style: dim}
	}
}

func (s *remoteSetupSurface) stopped() string {
	if s.step > 0 {
		return "Stopped /rc setup. The answers you chose are saved."
	}
	return "Stopped /rc setup. Nothing changed."
}

// remoteSetupSummary reads the settings back under their /settings names, so a save that failed shows as it stands.
func remoteSetupSummary(rc RemoteControlStatus, openingExisting bool) string {
	var b strings.Builder
	b.WriteString("Remote control on this machine:\n")
	fmt.Fprintf(&b, "  Allow remote session start       %s\n", boolOnOff(rc.RemoteStart))
	fmt.Fprintf(&b, "  Remote control for new sessions  %s\n", boolOnOff(rc.NewSessions))
	fmt.Fprintf(&b, "  Remote permission ceiling        %s\n", rc.Ceiling)
	if rc.RemoteStart {
		b.WriteString("It shows up on the piko page on the web within a few seconds.\n")
	}
	if openingExisting {
		b.WriteString("Opening existing sessions to the web app…\n")
	} else if rc.NewSessions && !rc.Enabled {
		b.WriteString("This session is not open to the web yet; /rc opens it.\n")
	}
	b.WriteString("Run /rc setup again, or /settings, to change these.")
	return b.String()
}
