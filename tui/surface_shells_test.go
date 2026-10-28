package tui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

var shellsEpoch = time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)

type stubShells struct {
	shells  []serverapi.Shell
	outputs map[string]serverapi.ShellOutput
	stopped []string
}

func (s *stubShells) Shells(context.Context) ([]serverapi.Shell, error) {
	return slices.Clone(s.shells), nil
}

func (s *stubShells) ShellOutput(_ context.Context, id string) (serverapi.ShellOutput, error) {
	return s.outputs[id], nil
}

func (s *stubShells) StopShell(_ context.Context, id string) error {
	s.stopped = append(s.stopped, id)
	s.end(id)
	return nil
}

// end takes a command off the running list, as its exit does.
func (s *stubShells) end(id string) {
	s.shells = slices.DeleteFunc(s.shells, func(sh serverapi.Shell) bool { return sh.ID == id })
}

func twoShells() *stubShells {
	return &stubShells{shells: []serverapi.Shell{
		{ID: "bash-1", Command: "npm run dev", Started: shellsEpoch},
		{ID: "bash-2", Command: "go test ./...", Started: shellsEpoch.Add(time.Minute)},
	}}
}

// openShells opens /tasks as the root does and lands its first read.
func openShells(t *testing.T, svc ShellService, want string) *shellsSurface {
	t.Helper()
	s := newShellsSurface(t.Context(), svc, want)
	s.now = func() time.Time { return shellsEpoch.Add(65 * time.Second) }
	relist(t, s)
	return s
}

// relist reads the commands again, as the panel's refresh tick does.
func relist(t *testing.T, s *shellsSurface) surfaceResult {
	t.Helper()
	res, _ := s.update(s.list()())
	return res
}

// shellsView renders the panel at the size the root gives it in an 80x40 terminal.
func shellsView(s *shellsSurface) string {
	var h surfaceHost
	return ansi.Strip(s.view(80, h.budget(40)))
}

func TestShellsPanelSaysWhenNothingRuns(t *testing.T) {
	s := openShells(t, &stubShells{}, "")
	if view := shellsView(s); !strings.Contains(view, "No tasks currently running") || strings.Contains(view, "active shell") {
		t.Errorf("an empty panel says nothing runs, with no count of none:\n%s", view)
	}
}

// With one command running there's nothing to choose, so the panel opens on it, and going back closes it.
func TestShellsPanelOpensOnTheOnlyCommand(t *testing.T) {
	svc := &stubShells{shells: []serverapi.Shell{{ID: "bash-1", Command: "npm run dev", Started: shellsEpoch}}}
	s := openShells(t, svc, "")
	if s.detail != "bash-1" {
		t.Fatalf("detail = %q, want the only command's", s.detail)
	}
	if res, _ := s.update(tea.KeyPressMsg{Code: tea.KeyLeft}); !res.close {
		t.Error("← from details the panel opened on should close it")
	}
}

// /tasks bash-1 opens that command's details; with others running, ← goes to the list.
func TestShellsPanelOpensTheNamedCommand(t *testing.T) {
	s := openShells(t, twoShells(), "bash-1")
	if s.detail != "bash-1" {
		t.Fatalf("detail = %q, want bash-1", s.detail)
	}
	if res, _ := s.update(tea.KeyPressMsg{Code: tea.KeyLeft}); res.close || s.detail != "" {
		t.Fatalf("← with others running: close=%v detail=%q, want the list", res.close, s.detail)
	}
	if s.selected() != "bash-1" {
		t.Errorf("selected = %q, want the command just left", s.selected())
	}
}

func TestShellDetailsShowTheLastTenLines(t *testing.T) {
	svc := twoShells()
	lines := make([]string, 12)
	for i := range lines {
		lines[i] = "line " + string(rune('a'+i))
	}
	svc.outputs = map[string]serverapi.ShellOutput{"bash-1": {Content: strings.Join(lines, "\n") + "\n", Bytes: 3 * 1024}}
	s := openShells(t, svc, "bash-1")
	s.update(s.readOutput()())

	view := shellsView(s)
	if !strings.Contains(view, "line c") || strings.Contains(view, "line b") || !strings.Contains(view, "Showing 10 lines of 3KB") {
		t.Errorf("want lines c to l, out of 3KB:\n%s", view)
	}
}

// Progress output rewrites its line with \r, so the details show the state it last drew.
func TestShellDetailsShowProgressAsItLastDrew(t *testing.T) {
	svc := twoShells()
	svc.outputs = map[string]serverapi.ShellOutput{"bash-1": {Content: "fetching 10%\rfetching 90%\r\ndone\r\n", Bytes: 33}}
	s := openShells(t, svc, "bash-1")
	s.update(s.readOutput()())

	if view := shellsView(s); !strings.Contains(view, "│ fetching 90%") || strings.Contains(view, "10%") || !strings.Contains(view, "│ done") {
		t.Errorf("want each line as it last drew:\n%s", view)
	}
}

// A short terminal shows fewer output lines rather than cutting the details off.
func TestShellDetailsFitAShortTerminal(t *testing.T) {
	svc := twoShells()
	svc.outputs = map[string]serverapi.ShellOutput{"bash-1": {Content: strings.Repeat("output\n", 20), Bytes: 140}}
	s := openShells(t, svc, "bash-1")
	s.update(s.readOutput()())

	var h surfaceHost
	view := ansi.Strip(s.view(80, h.budget(24)))
	if !strings.Contains(view, "Showing 6 lines") || strings.Contains(view, "resize terminal") {
		t.Errorf("details at 24 rows:\n%s", view)
	}
}

// A long command wraps under its label in the details, cut short so it can't push the output off screen.
func TestShellDetailsWrapALongCommand(t *testing.T) {
	svc := &stubShells{shells: []serverapi.Shell{{ID: "bash-1", Command: strings.Repeat("echo hello && ", 40), Started: shellsEpoch}}}
	s := openShells(t, svc, "")

	view := shellsView(s)
	lines := strings.Split(view, "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "Command: echo") })
	if i < 0 {
		t.Fatalf("no command in the details:\n%s", view)
	}
	command := lines[i : i+slices.Index(lines[i:], "")]
	if len(command) < 2 || !strings.HasPrefix(command[1], strings.Repeat(" ", len("Command: "))+"echo") || !strings.HasSuffix(command[len(command)-1], "…") {
		t.Errorf("want the command hung under its label and cut with …:\n%s", view)
	}
	for _, l := range lines {
		if ansi.StringWidth(l) > 80 {
			t.Errorf("line wider than the terminal: %q", l)
		}
	}
}

// x stops the selected command, and the selection takes the row that moves up into its place.
func TestShellsPanelStopsTheSelectedCommand(t *testing.T) {
	svc := twoShells()
	svc.shells = append(svc.shells, serverapi.Shell{ID: "bash-3", Command: "make watch", Started: shellsEpoch.Add(2 * time.Minute)})
	s := openShells(t, svc, "")
	s.update(tea.KeyPressMsg{Code: tea.KeyDown})
	_, cmd := s.update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	s.update(cmd())

	if !slices.Equal(svc.stopped, []string{"bash-2"}) {
		t.Fatalf("stopped = %v, want the selected bash-2", svc.stopped)
	}
	if view := shellsView(s); strings.Contains(view, "go test") || !strings.Contains(view, pickerPointer+"npm run dev") {
		t.Errorf("want bash-2 gone and bash-1 selected in its place:\n%s", view)
	}
}

// New commands list at the top, so one starting while you browse must not move the selection to another command.
func TestShellsPanelSelectionStaysOnItsCommand(t *testing.T) {
	svc := twoShells()
	s := openShells(t, svc, "")
	s.update(tea.KeyPressMsg{Code: tea.KeyDown})
	svc.shells = append(svc.shells, serverapi.Shell{ID: "bash-3", Command: "make watch", Started: shellsEpoch.Add(2 * time.Minute)})
	relist(t, s)

	if view := shellsView(s); !strings.Contains(view, pickerPointer+"npm run dev") {
		t.Errorf("the selection left npm run dev:\n%s", view)
	}
}

// A command that stops running leaves its details: for the list, or closing a panel opened on it.
func TestShellDetailsLeaveOnceTheCommandStops(t *testing.T) {
	svc := twoShells()
	s := openShells(t, svc, "")
	s.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if s.detail != "bash-2" {
		t.Fatalf("enter opened %q, want bash-2", s.detail)
	}
	svc.end("bash-2")
	if res := relist(t, s); res.close || s.detail != "" {
		t.Fatalf("after the stop: close=%v detail=%q, want the list", res.close, s.detail)
	}

	s = openShells(t, svc, "")
	svc.end("bash-1")
	if res := relist(t, s); !res.close {
		t.Error("the panel opened on the only command stayed open after it stopped")
	}
}

func TestShellDetailsCloseOnEscEnterAndSpace(t *testing.T) {
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyEscape}, {Code: tea.KeyEnter}, {Code: tea.KeySpace, Text: " "}} {
		s := openShells(t, twoShells(), "bash-1")
		if res, _ := s.update(k); !res.close {
			t.Errorf("%s in details did not close the panel", k)
		}
	}
}

// /tasks only reads and stops background commands, so it opens while a turn runs instead of queuing behind it.
func TestTasksOpensThePanelWhileATurnRuns(t *testing.T) {
	m := tailFS(t, &stubAgent{mode: "accept-edits"})
	m.cur().beginTurn(func() {})
	m = submitFS(t, m, "/tasks")

	requireSurface[*shellsSurface](t, m)
	if len(m.cur().queued) != 0 {
		t.Errorf("queued = %v, want /tasks run at once", m.cur().queued)
	}
	requirePhase(t, m, phaseTurn)
}
