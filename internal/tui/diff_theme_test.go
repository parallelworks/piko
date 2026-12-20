package tui

import (
	"encoding/json"
	"image/color"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v3/styles"
	"github.com/charmbracelet/x/ansi"
)

func setScheme(t *testing.T, name string) {
	t.Helper()
	prev := diffSchemeName
	diffSchemeName = name
	t.Cleanup(func() { diffSchemeName = prev })
}

// Swaps the whole map rather than adding a key: activeDiffTheme reads it on every rendered
// line, and a concurrent map write aborts the binary instead of reporting a race.
func setSchemes(t *testing.T, m map[string]diffScheme) {
	t.Helper()
	prev := diffSchemes
	diffSchemes = m
	t.Cleanup(func() { diffSchemes = prev })
}

func TestActiveDiffThemeSelectsScheme(t *testing.T) {
	setDark(t, true)
	setSchemes(t, map[string]diffScheme{
		defaultDiffScheme: diffSchemes[defaultDiffScheme],
		"test-only": {
			dark:  diffTheme{syntax: "monokai", codeFg: lipgloss.Color("#ffffff"), add: diffSide{bg: lipgloss.Color("#010203")}},
			light: diffTheme{syntax: "github", codeFg: lipgloss.Color("#000000"), add: diffSide{bg: lipgloss.Color("#040506")}},
		},
	})

	setScheme(t, "test-only")
	if got := activeDiffTheme().add.bg; got != lipgloss.Color("#010203") {
		t.Errorf("dark variant not selected, got %v", got)
	}

	setDark(t, false)
	if got := activeDiffTheme().add.bg; got != lipgloss.Color("#040506") {
		t.Errorf("light variant not selected, got %v", got)
	}
}

// A stale persisted scheme name must fall back to the default, not a zero-value theme
// that would render the diff with no colors at all.
func TestActiveDiffThemeFallsBackToDefault(t *testing.T) {
	setDark(t, true)
	setScheme(t, "no-such-scheme")

	got := activeDiffTheme()
	if want := diffSchemes[defaultDiffScheme].dark; got != want {
		t.Errorf("unknown scheme = %+v, want the default %+v", got, want)
	}
	if got.syntax == "" || got.codeFg == nil {
		t.Error("fallback produced a zero-value theme")
	}
}

// Both failures are silent: styles.Get returns chroma's fallback for a name it does not
// know, and an unset color renders the element with no styling at all.
func TestDiffSchemesAreValid(t *testing.T) {
	for name, scheme := range diffSchemes {
		for mode, th := range map[string]diffTheme{"dark": scheme.dark, "light": scheme.light} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				if got := styles.Get(th.syntax).Name; got != th.syntax {
					t.Errorf("chroma has no style %q; Get resolved to %q", th.syntax, got)
				}
				for label, c := range map[string]color.Color{
					"ctxFg": th.ctxFg, "sepFg": th.sepFg, "codeFg": th.codeFg,
					"del.bg": th.del.bg, "del.wordBg": th.del.wordBg, "del.markFg": th.del.markFg,
					"add.bg": th.add.bg, "add.wordBg": th.add.wordBg, "add.markFg": th.add.markFg,
				} {
					if c == nil {
						t.Errorf("%s is unset", label)
					}
				}
			})
		}
	}
}

// A file chroma has no lexer for gets no highlight data, so every row falls back to a theme
// color. Without the fallbacks the rows take the terminal's default fg, which on a dark
// background makes unchanged context the brightest text in the block.
func TestRenderEditDiffFallsBackToThemeColors(t *testing.T) {
	setDark(t, true)
	theme := activeDiffTheme()
	args, err := json.Marshal(map[string]string{
		"path":       "notes.unknownext",
		"old_string": "keep me\nalpha beta",
		"new_string": "keep me\nalpha gamma",
	})
	if err != nil {
		t.Fatal(err)
	}
	out := renderEditDiff("EditFile", string(args), 80, 0)

	want := fgRe.FindString(lipgloss.NewStyle().Foreground(theme.codeFg).Render("x"))
	for _, tc := range []struct {
		prefix string
		side   diffSide
	}{{"- ", theme.del}, {"+ ", theme.add}} {
		got := codeFgs(t, out, tc.prefix, tc.side)
		if len(got) != 1 || got[0] != want {
			t.Errorf("%q line should render entirely in codeFg %s, got %v", tc.prefix, want, got)
		}
	}

	ctx := diffLine(out, "keep me")
	if ctx == "" {
		t.Fatalf("no context line rendered:\n%s", ansi.Strip(out))
	}
	ctxWant := fgRe.FindString(lipgloss.NewStyle().Foreground(theme.ctxFg).Render("x"))
	if got := distinct(fgRe, ctx); len(got) != 1 || got[0] != ctxWant {
		t.Errorf("context line should render entirely in ctxFg %s, got %v", ctxWant, got)
	}
}
