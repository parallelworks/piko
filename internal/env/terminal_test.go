package env

import (
	"slices"
	"strings"
	"testing"
)

func TestSanitizeTerminalEnvKeepsOnlyAllowlistedPrintableValues(t *testing.T) {
	got := sanitizeTerminalEnv(map[string]string{
		"TERM_PROGRAM":     "iTerm.app",
		"TMUX_PANE":        "%3",
		"PATH":             "/tmp/evil",
		"LD_PRELOAD":       "/tmp/evil.so",
		"ITERM_SESSION_ID": "w0t0p0\nPATH=/tmp/evil",
		"TERM_SESSION_ID":  strings.Repeat("a", maxTerminalEnvValue+1),
	})
	want := map[string]string{"TERM_PROGRAM": "iTerm.app", "TMUX_PANE": "%3"}
	if len(got) != len(want) {
		t.Fatalf("sanitized = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestTerminalEnvStateReplacesTheDaemonsTerminal(t *testing.T) {
	base := []string{"PATH=/usr/bin", "TERM_PROGRAM=Apple_Terminal", "TMUX=/tmp/daemon,1,0", "HOME=/home/u"}

	var st Terminal
	if got := st.Apply(base); !slices.Equal(got, []string{"PATH=/usr/bin", "HOME=/home/u"}) {
		t.Fatalf("with nothing recorded, Apply = %v; the daemon's terminal must not leak", got)
	}

	st.Set(map[string]string{"TERM_PROGRAM": "ghostty", "PATH": "/tmp/evil"})
	want := []string{"PATH=/usr/bin", "HOME=/home/u", "TERM_PROGRAM=ghostty"}
	if got := st.Apply(base); !slices.Equal(got, want) {
		t.Fatalf("Apply = %v, want %v", got, want)
	}

	st.Set(nil)
	if got := st.Apply(base); !slices.Equal(got, want) {
		t.Fatalf("after a nil report, Apply = %v, want the previous context %v", got, want)
	}
}
