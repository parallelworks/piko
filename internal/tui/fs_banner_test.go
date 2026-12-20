package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func announced(t *testing.T, msg AnnouncementMsg) FSModel {
	t.Helper()
	m := sizedFS(t, NewFullscreenModel(Config{Ctx: t.Context(), Agent: &stubAgent{}, Banner: Banner{Note: "banner"}}), 80, 20)
	next, _ := m.Update(msg)
	return next.(FSModel)
}

// headerLines renders the root's first item, which must be the banner.
func headerLines(t *testing.T, m FSModel, width int) []string {
	t.Helper()
	items := m.session(rootSessionID).items
	banner, ok := items[0].(*bannerItem)
	if !ok {
		t.Fatalf("first transcript item is %#v, want the banner", items[0])
	}
	return banner.render(width)
}

func TestAnnouncementShowsUnderTheHeaderCreditedToTheOrganization(t *testing.T) {
	m := announced(t, AnnouncementMsg{From: "Acme Corp", Text: "  New models are available.\nRun /model to switch.\x1b]52;c;aGk=\x07\u009b  "})
	rendered := strings.Join(headerLines(t, m, 80), "\n")
	if strings.Contains(rendered, "\x1b]") || strings.Contains(rendered, "\x07") || strings.ContainsRune(rendered, 0x9b) {
		t.Errorf("an escape sequence from the announcement reached the terminal: %q", rendered)
	}
	want := "banner\n\n▎ Message from Acme Corp:\n▎ New models are available.\n▎ Run /model to switch.]52;c;aGk="
	if got := ansi.Strip(rendered); got != want {
		t.Errorf("header renders %q, want %q", got, want)
	}
}

func TestOwnAnnouncementShowsWithoutCredit(t *testing.T) {
	m := announced(t, AnnouncementMsg{Text: "Back up before Friday."})
	want := "banner\n\n▎ Back up before Friday."
	if got := ansi.Strip(strings.Join(headerLines(t, m, 80), "\n")); got != want {
		t.Errorf("header renders %q, want %q", got, want)
	}
}

func TestAnnouncementWrapsBesideItsBar(t *testing.T) {
	m := announced(t, AnnouncementMsg{From: "Acme Corp", Text: strings.Repeat("maintenance window ", 10)})
	lines := headerLines(t, m, 30)
	announcement := lines[2:]
	if len(announcement) < 3 {
		t.Fatalf("announcement took %d lines at 30 cells, want it wrapped", len(announcement))
	}
	for _, line := range announcement {
		if w := ansi.StringWidth(line); w > 30 {
			t.Errorf("line %q is %d cells wide, past the 30-cell window", ansi.Strip(line), w)
		}
		if !strings.HasPrefix(ansi.Strip(line), "▎ ") {
			t.Errorf("line %q is missing the bar", ansi.Strip(line))
		}
	}
}

func TestAnnouncementStaysUnderTheHeaderWhenTheTranscriptIsRebuilt(t *testing.T) {
	m := announced(t, AnnouncementMsg{From: "Acme Corp", Text: "New models are available."})
	want := ansi.Strip(strings.Join(headerLines(t, m, 80), "\n"))

	m.reseedFromHistory(m.session(rootSessionID))
	if got := ansi.Strip(strings.Join(headerLines(t, m, 80), "\n")); got != want {
		t.Errorf("after a history rebuild the header renders %q, want %q", got, want)
	}

	next, _ := m.Update(SessionClearedMsg{Text: "cleared"})
	m = next.(FSModel)
	if got := ansi.Strip(strings.Join(headerLines(t, m, 80), "\n")); got != want {
		t.Errorf("after /clear the header renders %q, want %q", got, want)
	}
}

func TestSessionHeader(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cases := []struct {
		name, workspace, host, want string
	}{
		{"inside home", filepath.Join(home, "development", "core"), "cloud.parallel.works", filepath.Join("~", "development", "core") + " · cloud.parallel.works"},
		{"sibling sharing the home prefix", home + "-other", "", home + "-other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := "\n  >_ piko (v7.69.0)\n     " + tc.want
			if got := ansi.Strip(Banner{Version: "v7.69.0", Workspace: tc.workspace, Host: tc.host}.render()); got != want {
				t.Errorf("banner = %q, want %q", got, want)
			}
		})
	}
}
