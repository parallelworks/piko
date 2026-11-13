package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestPullRequestLabel(t *testing.T) {
	tests := map[string]string{
		"https://github.com/parallelworks/core/pull/23375": "parallelworks/core#23375",
		"https://github.com/parallelworks/core":            "",
		"https://github.com/evil\x1b]0;x\x07/r/pull/1":     "",
		"https://github.com/o/r/pull/1\x1b[2J":             "",
		"":                                                 "",

		"https://gitlab.com/parallelworks/core/-/merge_requests/12":      "parallelworks/core!12",
		"https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests/7": "hpc/solvers/mesh!7",
		"https://gitlab.com/parallelworks/core/-/merge_requests":         "",
		"https://gitlab.com/evil\x1b]0;x\x07/r/-/merge_requests/1":       "",
		"https://gitlab.com/o/r/-/merge_requests/1\x1b[2J":               "",
	}
	for url, want := range tests {
		if got := pullRequestLabel(url); got != want {
			t.Errorf("pullRequestLabel(%q) = %q, want %q", url, got, want)
		}
	}
}

func TestPullRequestIconAndName(t *testing.T) {
	tests := []struct{ state, icon, name string }{
		{serverapi.PullRequestOpen, "○", "Open"},
		{serverapi.PullRequestDraft, "◌", "Draft"},
		{serverapi.PullRequestMerged, "✓", "Merged"},
		{serverapi.PullRequestClosed, "×", "Closed"},
		{"", "", ""},
		{"queued", "", ""},
	}
	for _, tt := range tests {
		if got := ansi.Strip(pullRequestIcon(tt.state)); got != tt.icon {
			t.Errorf("pullRequestIcon(%q) = %q, want %q", tt.state, got, tt.icon)
		}
		if got := pullRequestStateName(tt.state); got != tt.name {
			t.Errorf("pullRequestStateName(%q) = %q, want %q", tt.state, got, tt.name)
		}
	}
}

func TestResumePickerShowsPullRequestState(t *testing.T) {
	const merged = "https://github.com/parallelworks/core/pull/23272"
	const open = "https://github.com/parallelworks/foundation/pull/41"
	p := newSessionPickerSurface(&stubSessions{sessions: []SessionInfo{
		{Id: "a", Name: "Triage e2e tests", PullRequests: []string{merged, open}, PullRequestStates: map[string]string{merged: serverapi.PullRequestMerged, open: serverapi.PullRequestOpen}},
		{Id: "b", Name: "Ping volume"},
		{Id: "c", Name: "Nightly report", PullRequests: []string{"https://github.com/parallelworks/core/pull/23375"}},
	}}, "", "", scopeAll)

	view := ansi.Strip(p.view(120, 20))
	if !strings.Contains(view, "Triage e2e tests · ✓ parallelworks/core#23272 · ○ parallelworks/foundation#41") {
		t.Fatalf("each pull request should show its own icon:\n%s", view)
	}
	if !strings.Contains(view, "Nightly report · parallelworks/core#23375") {
		t.Fatalf("a pull request whose state is not known yet should show without an icon:\n%s", view)
	}

	p.expanded = true
	view = ansi.Strip(p.view(120, 30))
	for _, want := range []string{"pull request: ✓ Merged · " + merged, "pull request: ○ Open · " + open} {
		if !strings.Contains(view, want) {
			t.Fatalf("expanded row lacks %q:\n%s", want, view)
		}
	}

	p.setQuery("merged")
	p.recompute()
	if len(p.filtered) != 1 || p.filtered[0].Id != "a" {
		t.Fatalf("searching for merged found %v", p.filtered)
	}
}

func TestResumePickerShowsAGitLabMergeRequest(t *testing.T) {
	const draft = "https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests/7"
	p := newSessionPickerSurface(&stubSessions{sessions: []SessionInfo{
		{Id: "a", Name: "Refine the mesh", PullRequests: []string{draft}, PullRequestStates: map[string]string{draft: serverapi.PullRequestDraft}},
		{Id: "b", Name: "Ping volume"},
	}}, "", "", scopeAll)

	if view := ansi.Strip(p.view(120, 20)); !strings.Contains(view, "Refine the mesh · ◌ hpc/solvers/mesh!7") {
		t.Fatalf("a merge request should show as GitLab writes it:\n%s", view)
	}
	p.expanded = true
	if view, want := ansi.Strip(p.view(120, 30)), "merge request: ◌ Draft · "+draft; !strings.Contains(view, want) {
		t.Fatalf("expanded row lacks %q:\n%s", want, view)
	}

	p.setQuery("mesh!7")
	p.recompute()
	if len(p.filtered) != 1 || p.filtered[0].Id != "a" {
		t.Fatalf("searching for mesh!7 found %v", p.filtered)
	}
}
