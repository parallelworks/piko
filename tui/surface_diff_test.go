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

func testWorkspaceDiff() serverapi.WorkspaceDiff {
	finalize := serverapi.DiffFile{
		Path: "cmd/ingress/internal/runfinalize/runfinalize.go", Status: serverapi.DiffModified, Added: 3, Removed: 1,
		Hunks: []serverapi.DiffHunk{{OldStart: 610, NewStart: 610, Lines: []string{
			" func (s *sweeper) finalize(ctx context.Context) error {",
			" \trun := s.run",
			"-\treturn nil",
			"+\tif err := s.flush(ctx); err != nil {",
			"+\t\treturn err",
			"+\t}",
			" }",
		}}},
	}
	notes := serverapi.DiffFile{
		Path: "docs/notes.md", Status: serverapi.DiffAdded, Added: 2,
		Hunks: []serverapi.DiffHunk{{OldStart: 1, NewStart: 1, Lines: []string{"+# Notes", "+Flush before finalizing."}}},
	}
	old := serverapi.DiffFile{Path: "scripts/old.sh", Status: serverapi.DiffDeleted, Removed: 9}
	logo := serverapi.DiffFile{Path: "assets/logo.png", Status: serverapi.DiffModified, Binary: true}
	return serverapi.WorkspaceDiff{
		Session:     serverapi.DiffSource{Files: []serverapi.DiffFile{logo, finalize, notes, old}},
		Uncommitted: &serverapi.DiffSource{Files: []serverapi.DiffFile{finalize}},
		Turns: []serverapi.DiffTurn{
			{Number: 3, Prompt: "flush before finalizing\nthen write it down", Diff: serverapi.DiffSource{Files: []serverapi.DiffFile{finalize, notes}}},
			{Number: 1, Prompt: "drop the old script", Diff: serverapi.DiffSource{Files: []serverapi.DiffFile{old}}},
		},
	}
}

// openDiff runs /diff as the user types it and lands the panel's read.
func openDiff(t *testing.T, m FSModel) FSModel {
	t.Helper()
	m.composer.textarea.SetValue("/diff")
	u, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	return landAll(u.(FSModel), cmd)
}

func diffFS(t *testing.T, diff serverapi.WorkspaceDiff) FSModel {
	t.Helper()
	m := goldenFS(t)
	m.agent.(*stubAgent).workspaceDiff = diff
	return openDiff(t, m)
}

func TestGoldenDiffSession(t *testing.T) {
	snapshot(t, diffFS(t, testWorkspaceDiff()))
}

func TestGoldenDiffFile(t *testing.T) {
	m := diffFS(t, testWorkspaceDiff())
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	snapshot(t, fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}))
}

func TestDiffPanelHasNoUncommittedTabOutsideAGitRepository(t *testing.T) {
	diff := testWorkspaceDiff()
	diff.Uncommitted = nil
	var titles []string
	for _, tab := range requireSurface[*diffSurface](t, diffFS(t, diff)).tabs {
		titles = append(titles, tab.title())
	}
	if want := []string{"Session", "T3", "T1"}; !slices.Equal(titles, want) {
		t.Errorf("tabs = %q, want %q", titles, want)
	}
}

func TestDiffPanelHeadsATurnWithItsPromptsFirstLine(t *testing.T) {
	body := ansi.Strip(requireSurface[*diffSurface](t, diffFS(t, testWorkspaceDiff())).tabs[2].body(80, 12))
	if !strings.HasPrefix(body, `Turn 3 · "flush before finalizing"`+"\n") || !strings.Contains(body, "2 files changed +5 −1") {
		t.Errorf("turn 3's tab reads:\n%s", body)
	}
}

func TestDiffPanelWrapsALongPromptToThreeRows(t *testing.T) {
	tabs := diffTabs(serverapi.WorkspaceDiff{Turns: []serverapi.DiffTurn{{
		Number: 3, Prompt: "make the sweeper flush its buffered runs before it finalizes them and notes it",
	}}})
	rows := strings.Split(ansi.Strip(tabs[1].body(24, 20)), "\n")
	want := []string{`Turn 3 · "make the`, "sweeper flush its", "buffered runs before it…", ""}
	if !slices.Equal(rows[:4], want) {
		t.Errorf("heading rows = %q, want %q", rows[:4], want)
	}
}

func TestDiffPanelWrapsALongLineShowingItsNumberOnce(t *testing.T) {
	file := serverapi.DiffFile{Path: "notes.txt", Status: serverapi.DiffModified, Added: 1, Hunks: []serverapi.DiffHunk{{OldStart: 1, NewStart: 1, Lines: []string{
		" the quick brown fox jumps over the lazy dog",
		"+a second line that also runs long",
	}}}}
	tab := &diffTab{source: serverapi.DiffSource{Files: []serverapi.DiffFile{file}}}
	tab.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	var rows []string
	for row := range strings.SplitSeq(ansi.Strip(tab.body(24, 20)), "\n") {
		rows = append(rows, strings.TrimRight(row, " "))
	}
	want := []string{
		"1    the quick brown fox",
		"      jumps over the laz",
		"     y dog",
		"2  + a second line that",
		"     also runs long",
	}
	if !slices.Equal(rows[2:], want) {
		t.Errorf("file rows = %q, want %q", rows[2:], want)
	}
}

func TestDiffPanelEscLeavesAFileThenClosesThePanel(t *testing.T) {
	view := func(m FSModel) string { return ansi.Strip(requireSurface[*diffSurface](t, m).view(80, 20)) }
	m := fsKey(t, diffFS(t, testWorkspaceDiff()), tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := view(m); !strings.Contains(got, "No lines to show") {
		t.Fatalf("enter on the binary file shows:\n%s", got)
	}
	m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if got := view(m); !strings.Contains(got, "enter/→ view") {
		t.Fatalf("esc in a file shows:\n%s", got)
	}
	if m = fsKey(t, m, tea.KeyPressMsg{Code: tea.KeyEscape}); m.host.owner() != nil {
		t.Error("esc in the list left the panel open")
	}
}

func TestDiffPanelSaysWhenNothingChanged(t *testing.T) {
	d := requireSurface[*diffSurface](t, diffFS(t, serverapi.WorkspaceDiff{Uncommitted: &serverapi.DiffSource{}}))
	for i, want := range []string{"No changes yet", "No uncommitted changes"} {
		if body := ansi.Strip(d.tabs[i].body(80, 10)); !strings.Contains(body, want) {
			t.Errorf("tab %d reads %q, want %q", i, body, want)
		}
	}
}

func TestDiffPanelSaysWhyTheReadFailed(t *testing.T) {
	m := goldenFS(t)
	reason := `Get "http://unix/v1/sessions/s1/diff": dial unix /home/me/.local/state/pw/daemon.sock: connect: no such file or directory`
	m.agent.(*stubAgent).workspaceDiffErr = errors.New(reason)
	d := requireSurface[*diffSurface](t, openDiff(t, m))
	view := ansi.Strip(d.view(80, 10))
	if !strings.Contains(strings.Join(strings.Fields(view), " "), "Could not read the changes: "+reason) {
		t.Errorf("panel reads:\n%s", view)
	}
}

func TestDiffPanelPagesAFileWithoutSkippingLines(t *testing.T) {
	var lines []string
	for i := range 40 {
		lines = append(lines, fmt.Sprintf("+line %d", i+1))
	}
	file := serverapi.DiffFile{Path: "long.txt", Status: serverapi.DiffAdded, Added: 40, Hunks: []serverapi.DiffHunk{{OldStart: 1, NewStart: 1, Lines: lines}}}
	tab := &diffTab{source: serverapi.DiffSource{Files: []serverapi.DiffFile{file}}}
	tab.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	shown := func() []string {
		var got []string
		for line := range strings.SplitSeq(ansi.Strip(tab.body(80, 12)), "\n") {
			if _, text, ok := strings.Cut(line, "+ "); ok {
				got = append(got, strings.TrimSpace(text))
			}
		}
		return got
	}
	var seen []string
	for range 6 {
		seen = append(seen, shown()...)
		tab.update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	for i := range 40 {
		if want := fmt.Sprintf("line %d", i+1); !slices.Contains(seen, want) {
			t.Fatalf("paging skipped %q; saw %q", want, seen)
		}
	}
}
