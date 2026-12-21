package tui

import (
	"image/color"

	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v3"
)

// The chroma style travels with the block colors because a syntax palette is only
// legible on the backgrounds it was chosen against; codeFg catches what it leaves uncolored.
type diffTheme struct {
	syntax               string
	ctxFg, sepFg, codeFg color.Color
	del, add             diffSide
	// lift is chroma Brighten's factor, signed away from the background: it brightens
	// for a dark scheme, and a negative value darkens for a light one.
	lift float64
}

// markFg colors the gutter number and the +/- marker.
type diffSide struct {
	bg, wordBg, markFg color.Color
}

type diffScheme struct{ dark, light diffTheme }

const defaultDiffScheme = "default"

// monokai over github-dark: github-dark's palette is pastel (#ff7b72 keywords, #d2a8ff
// functions), which is what reads as washed out on a saturated diff background.
var diffSchemes = map[string]diffScheme{
	defaultDiffScheme: {
		dark: diffTheme{
			syntax: "monokai",
			ctxFg:  lipgloss.Color("#888986"),
			sepFg:  lipgloss.Color("#484f58"),
			codeFg: lipgloss.Color("#f8f8f2"),
			del:    hexSide("#3b0502", "#590c05", "#d7615e"),
			add:    hexSide("#032801", "#064604", "#53c655"),
			lift:   emphasisLift,
		},
		light: diffTheme{
			syntax: "github",
			ctxFg:  lipgloss.Color("#6e7781"),
			sepFg:  lipgloss.Color("#afb8c1"),
			codeFg: lipgloss.Color("#1f2328"),
			del:    hexSide("#ffebe9", "#ffc9c2", "#cf222e"),
			add:    hexSide("#e6ffec", "#abf2bc", "#1a7f37"),
			lift:   -emphasisLift,
		},
	},
}

func hexSide(bg, wordBg, markFg string) diffSide {
	return diffSide{bg: lipgloss.Color(bg), wordBg: lipgloss.Color(wordBg), markFg: lipgloss.Color(markFg)}
}

var diffSchemeName = defaultDiffScheme

// An unknown name falls back to the default, so a stale persisted setting stays safe.
func activeDiffTheme() diffTheme {
	s, ok := diffSchemes[diffSchemeName]
	if !ok {
		s = diffSchemes[defaultDiffScheme]
	}
	if mdDark {
		return s.dark
	}
	return s.light
}

// emphasisLift is the magnitude of the token shift inside a word-level change; each theme
// signs it. codeFg is exempt, so a removed line shows emphasis by background alone.
const emphasisLift = 0.28

func liftHex(hex string, lift float64) string {
	c := chroma.ParseColour(hex)
	if !c.IsSet() {
		return hex
	}
	return c.Brighten(lift).String()
}
