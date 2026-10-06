package tui

import (
	"path/filepath"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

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
			want := "\n  >_ Parallel Works Code (v7.69.0)\n     " + tc.want
			if got := ansi.Strip(SessionHeader("v7.69.0", tc.workspace, tc.host)); got != want {
				t.Errorf("SessionHeader = %q, want %q", got, want)
			}
		})
	}
}
