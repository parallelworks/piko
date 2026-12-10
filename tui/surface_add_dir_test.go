package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

// landAddDir lands a directory check and the /add-dir or /permissions round trip it starts, as the program would.
func landAddDir(t *testing.T, m FSModel, cmd tea.Cmd) FSModel {
	t.Helper()
	msgs := collectCmdMsgs(cmd)
	for i := 0; i < len(msgs); i++ {
		switch msgs[i].(type) {
		case dirCheckedMsg, dirAddedMsg, rulesChangedMsg, noticeMsg:
			next, follow := m.Update(msgs[i])
			m = next.(FSModel)
			msgs = append(msgs, collectCmdMsgs(follow)...)
		}
	}
	return m
}

func pressAddDir(t *testing.T, m FSModel, k tea.KeyPressMsg) FSModel {
	t.Helper()
	u, cmd := m.Update(k)
	return landAddDir(t, u.(FSModel), cmd)
}

func submitAddDir(t *testing.T, m FSModel, text string) FSModel {
	t.Helper()
	m.composer.textarea.SetValue(text)
	return pressAddDir(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
}

func pasteAddDir(t *testing.T, m FSModel, text string) FSModel {
	t.Helper()
	u, cmd := m.Update(tea.PasteMsg{Content: text})
	return landAddDir(t, u.(FSModel), cmd)
}

// requireNotice fails unless the viewed transcript's last notice reads want in style.
func requireNotice(t *testing.T, m FSModel, want string, style interface{ Render(...string) string }) {
	t.Helper()
	for _, it := range slices.Backward(m.cur().items) {
		if n, ok := it.(*noticeItem); ok {
			if n.text != want || n.style.Render("x") != style.Render("x") {
				t.Errorf("last notice = %q in %q, want %q in %q", n.text, n.style.Render("x"), want, style.Render("x"))
			}
			return
		}
	}
	t.Errorf("no notice; want %q", want)
}

func addDirFS(t *testing.T, stub *stubAgent) FSModel {
	t.Helper()
	return sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: stub}), 80, 24)
}

func TestAddDirTypedPathAsksBeforeAdding(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	checks := map[string]serverapi.DirectoryCheck{"~/data": {Path: "/home/me/data"}}
	for name, tc := range map[string]struct {
		key    tea.KeyPressMsg
		calls  []string
		notice string
	}{
		"for this session": {key: tea.KeyPressMsg{Code: '1', Text: "1"}, calls: []string{"add-dir /home/me/data"}, notice: "Added /home/me/data"},
		"and remember":     {key: tea.KeyPressMsg{Code: '2', Text: "2"}, calls: []string{"add-dir --remember /home/me/data"}, notice: "Added /home/me/data"},
		"no":               {key: tea.KeyPressMsg{Code: '3', Text: "3"}, notice: "Did not add /home/me/data as a working directory."},
		"esc":              {key: tea.KeyPressMsg{Code: tea.KeyEscape}, notice: "Did not add /home/me/data as a working directory."},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &stubAgent{mode: "accept-edits", dirChecks: checks, slashResult: "Added /home/me/data as a working directory for this session · /permissions to manage"}
			m := submitAddDir(t, addDirFS(t, stub), "/add-dir ~/data")
			c := requireSurface[*addDirChoice](t, m)
			if c.title != "Add directory to workspace" || c.subject != "~/data" {
				t.Errorf("the choice asks %q about %q", c.title, c.subject)
			}
			if len(stub.slashCalls) != 0 {
				t.Fatalf("ran %q before the choice", stub.slashCalls)
			}
			m = pressAddDir(t, m, tc.key)
			if !slices.Equal(stub.slashCalls, tc.calls) {
				t.Errorf("ran %q, want %q", stub.slashCalls, tc.calls)
			}
			if m.host.owner() != nil {
				t.Errorf("%T stayed open", m.host.owner())
			}
			if !transcriptHas(m.cur().items, tc.notice) {
				t.Errorf("no notice %q", tc.notice)
			}
		})
	}
}

func TestAddDirTypedPathItCantAddIsAnError(t *testing.T) {
	problem := "Path /ws/core/nope was not found."
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{"nope": {Path: "/ws/core/nope", Problem: problem}}}
	m := submitAddDir(t, addDirFS(t, stub), "/add-dir nope")
	if m.host.owner() != nil {
		t.Errorf("%T opened for a directory it can't add", m.host.owner())
	}
	requireNotice(t, m, problem, errorStyle)
	if len(stub.slashCalls) != 0 {
		t.Errorf("ran %q", stub.slashCalls)
	}
}

func TestAddDirRememberRunsWithoutAsking(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	submitAddDir(t, addDirFS(t, stub), "/add-dir --remember /data")
	if len(stub.dirCheckCalls) != 0 || !slices.Equal(stub.slashCalls, []string{"add-dir --remember /data"}) {
		t.Errorf("checked %q and ran %q, want /add-dir run as typed", stub.dirCheckCalls, stub.slashCalls)
	}
}

// A running turn reads the added directory at its next tool call, so /add-dir needn't wait for it.
func TestAddDirAsksMidTurn(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{"/data": {Path: "/data"}}}
	m := tailFS(t, stub)
	m = submitAddDir(t, m, "/add-dir /data")
	requireSurface[*addDirChoice](t, m)
	m = pressAddDir(t, m, tea.KeyPressMsg{Code: '1', Text: "1"})
	if !slices.Equal(stub.slashCalls, []string{"add-dir /data"}) || len(m.cur().queued) != 0 {
		t.Errorf("ran %q and queued %q, want /add-dir run during the turn", stub.slashCalls, m.cur().queued)
	}

	m = submitAddDir(t, m, "/add-dir")
	requireSurface[*addDirSurface](t, m)
}

func addDirDialog(t *testing.T, stub *stubAgent) FSModel {
	t.Helper()
	m := submitAddDir(t, addDirFS(t, stub), "/add-dir")
	requireSurface[*addDirSurface](t, m)
	return m
}

func addDirView(t *testing.T, m FSModel) string {
	t.Helper()
	return ansi.Strip(requireSurface[*addDirSurface](t, m).view(60, 30))
}

func TestAddDirDialogListsMatchesAsYouType(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{
		"~/dev/co":  {Completions: []string{"/home/me/dev/code/", "/home/me/dev/core/"}},
		"~/dev/cor": {Completions: []string{"/home/me/dev/core/"}},
	}}
	m := pasteAddDir(t, addDirDialog(t, stub), "~/dev/co")
	if view := addDirView(t, m); !strings.Contains(view, "\n❯ code/\n  core/\n") {
		t.Errorf("typing ~/dev/co listed:\n%s\nwant both matches, the first selected", view)
	}
	m = pressAddDir(t, m, tea.KeyPressMsg{Code: 'r', Text: "r"})
	if view := addDirView(t, m); strings.Contains(view, "code/") || !strings.Contains(view, "\n❯ core/\n") {
		t.Errorf("typing ~/dev/cor listed:\n%s\nwant only core/", view)
	}
	m = pressAddDir(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if view := addDirView(t, m); !strings.Contains(view, "\n❯ code/\n  core/\n") {
		t.Errorf("deleting back to ~/dev/co listed:\n%s\nwant both matches again", view)
	}
}

func TestAddDirDialogEmptyInputListsNothing(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{"/": {Completions: []string{"/usr/"}}}}
	m := pasteAddDir(t, addDirDialog(t, stub), "/")
	m = pressAddDir(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if view := addDirView(t, m); strings.Contains(view, "usr/") || len(stub.dirCheckCalls) != 1 {
		t.Errorf("clearing the input checked %q and listed:\n%s\nwant no check and no list", stub.dirCheckCalls, view)
	}
}

func TestAddDirDialogTabFillsInTheSelectedMatch(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{
		"/data/c":     {Completions: []string{"/data/code/", "/data/core/"}},
		"/data/core/": {Completions: []string{"/data/core/raw/"}},
	}}
	m := pasteAddDir(t, addDirDialog(t, stub), "/data/c")
	m = pressAddDir(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = pressAddDir(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if got := requireSurface[*addDirSurface](t, m).input.Value(); got != "/data/core/" {
		t.Errorf("tab on the second match left %q, want /data/core/", got)
	}
	if view := addDirView(t, m); !strings.Contains(view, "\n❯ raw/\n") {
		t.Errorf("after tab the list reads:\n%s\nwant what /data/core/ holds", view)
	}
}

func TestAddDirDialogTabWithNoMatchesKeepsTheInput(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := pressAddDir(t, pasteAddDir(t, addDirDialog(t, stub), "/nowhere"), tea.KeyPressMsg{Code: tea.KeyTab})
	if got := requireSurface[*addDirSurface](t, m).input.Value(); got != "/nowhere" {
		t.Errorf("tab with nothing listed left %q", got)
	}
}

// The list on screen while the input's own check is out belongs to an earlier input, so tab would overwrite what was typed.
func TestAddDirDialogTabWaitsForTheInputsOwnList(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{
		"/data/":    {Completions: []string{"/data/alpha/", "/data/core/"}},
		"/data/cor": {Completions: []string{"/data/core/"}},
	}}
	m := pasteAddDir(t, addDirDialog(t, stub), "/data/")
	u, listing := m.Update(tea.PasteMsg{Content: "cor"})
	m = pressAddDir(t, u.(FSModel), tea.KeyPressMsg{Code: tea.KeyTab})
	if got := requireSurface[*addDirSurface](t, m).input.Value(); got != "/data/cor" {
		t.Fatalf("tab before /data/cor's list landed left %q, want /data/cor", got)
	}
	m = pressAddDir(t, landAddDir(t, m, listing), tea.KeyPressMsg{Code: tea.KeyTab})
	if got := requireSurface[*addDirSurface](t, m).input.Value(); got != "/data/core/" {
		t.Errorf("tab once /data/cor's list landed left %q, want /data/core/", got)
	}
}

func TestAddDirDialogEnterAddsTheTypedPathNotTheSelection(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{"/data": {Path: "/data", Completions: []string{"/data/raw/"}}}}
	pressAddDir(t, pasteAddDir(t, addDirDialog(t, stub), "/data"), tea.KeyPressMsg{Code: tea.KeyEnter})
	if want := []string{"add-dir /data"}; !slices.Equal(stub.slashCalls, want) {
		t.Errorf("ran %q, want %q", stub.slashCalls, want)
	}
}

// A short terminal lists fewer matches rather than push the dialog's input off screen.
func TestAddDirDialogFitsItsHeight(t *testing.T) {
	s := newAddDirSurface(t.Context(), &stubAgent{})
	for i := range 11 {
		s.matches = append(s.matches, fmt.Sprintf("/data/d%d/", i))
	}
	for height, want := range map[int]string{12: "", 15: "↓ 10 more", 30: "↓ 1 more"} {
		view := ansi.Strip(s.view(60, height))
		if lines := strings.Count(view, "\n") + 1; lines > height || !strings.Contains(view, want) {
			t.Errorf("at %d rows the dialog takes %d and reads:\n%s\nwant it to fit and say %q", height, lines, view, want)
		}
	}
}

func TestAddDirDialogScrollsToTheSelectedMatch(t *testing.T) {
	var many []string
	for i := range 12 {
		many = append(many, fmt.Sprintf("/data/d%02d/", i))
	}
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{"/data/": {Completions: many}}}
	m := pasteAddDir(t, addDirDialog(t, stub), "/data/")
	for range 11 {
		m = pressAddDir(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if view := addDirView(t, m); !strings.Contains(view, "↑ 2 more") || !strings.Contains(view, "\n❯ d11/\n") || strings.Contains(view, "d01/") {
		t.Errorf("the last of twelve selected lists:\n%s\nwant the last ten under a count of the two above", view)
	}
}

func TestAddDirDialogKeepsAProblemInline(t *testing.T) {
	problem := "/etc/hosts is not a directory. Did you want its parent, /etc, instead?"
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{"/etc/hosts": {Path: "/etc/hosts", Problem: problem}}}
	m := pasteAddDir(t, addDirDialog(t, stub), "/etc/hosts")
	m = pressAddDir(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	s := requireSurface[*addDirSurface](t, m)
	if view := ansi.Strip(s.view(200, 30)); !strings.Contains(view, problem) {
		t.Errorf("the dialog doesn't say why:\n%s", view)
	}
	if len(stub.slashCalls) != 0 {
		t.Errorf("ran %q for a file", stub.slashCalls)
	}
}

func TestAddDirDialogAddsForThisSession(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{"~/my data": {Path: "/home/me/my data"}}, slashResult: "Added /home/me/my data as a working directory for this session · /permissions to manage"}
	m := pasteAddDir(t, addDirDialog(t, stub), "~/my data")
	m = pressAddDir(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if want := []string{`add-dir "/home/me/my data"`}; !slices.Equal(stub.slashCalls, want) {
		t.Errorf("ran %q, want %q", stub.slashCalls, want)
	}
	if m.host.owner() != nil {
		t.Errorf("%T stayed open", m.host.owner())
	}
	requireNotice(t, m, stub.slashResult, dimStyle)
}

func TestAddDirDialogEscAddsNothing(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits"}
	m := pressAddDir(t, pasteAddDir(t, addDirDialog(t, stub), "/data"), tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.host.owner() != nil || !slices.Equal(stub.dirCheckCalls, []string{"/data"}) || len(stub.slashCalls) != 0 {
		t.Errorf("esc left %T, checked %q, ran %q; want only the typed path's listing checked", m.host.owner(), stub.dirCheckCalls, stub.slashCalls)
	}
	requireNotice(t, m, "Did not add a working directory.", dimStyle)
}

// A list landing after a later keystroke's would offer directories the input no longer matches.
func TestAddDirDialogDropsAStaleCheck(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{"/da": {Completions: []string{"/data/"}}}}
	u, stale := addDirDialog(t, stub).Update(tea.PasteMsg{Content: "/da"})
	m := pressAddDir(t, u.(FSModel), tea.KeyPressMsg{Code: 'x', Text: "x"})
	m = landAddDir(t, m, stale)
	if view := addDirView(t, m); strings.Contains(view, "data/") {
		t.Errorf("/da's list replaced /dax's:\n%s", view)
	}
}

func TestAddDirDialogSaysWhenTheCheckFails(t *testing.T) {
	stub := &stubAgent{mode: "accept-edits", dirChecks: map[string]serverapi.DirectoryCheck{"/data": {Path: "/data", Completions: []string{"/data/raw/"}}}}
	m := pasteAddDir(t, addDirDialog(t, stub), "/data")
	stub.dirCheckErr = errors.New("daemon gone")
	m = pressAddDir(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if view := ansi.Strip(requireSurface[*addDirSurface](t, m).view(80, 30)); !strings.Contains(view, "Could not check the directory: daemon gone") || strings.Contains(view, "raw/") {
		t.Errorf("enter's failed check left:\n%s\nwant it said, and nothing listed", view)
	}
}
