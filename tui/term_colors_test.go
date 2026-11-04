package tui

import (
	"bytes"
	"image/color"
	"strings"
	"testing"
	"testing/iotest"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
)

func TestMutedColorStaysLegibleAndDimmer(t *testing.T) {
	palettes := []struct {
		name, fg, bg string
		dims         bool // body text has the contrast to spare for a dimmer color
	}{
		{"iTerm2 default", "#bbbbbb", "#000000", true},
		{"Solarized dark on a custom background", "#eeeeee", "#1e3a4a", true},
		{"Solarized dark", "#839496", "#002b36", false},
		{"plain light", "#000000", "#ffffff", true},
		{"Solarized light", "#657b83", "#fdf6e3", false},
		{"mid gray", "#ffffff", "#808080", false},
	}
	for _, p := range palettes {
		t.Run(p.name, func(t *testing.T) {
			fg, bg := lipgloss.Color(p.fg), lipgloss.Color(p.bg)
			muted := mutedColor(fg, bg, colorprofile.TrueColor)
			got, body := contrastRatio(muted, bg), contrastRatio(fg, bg)
			if floor := min(minTextContrast, body); got < floor {
				t.Errorf("muted %s on %s is %.2f:1, want at least %.2f:1", hexColor(muted), p.bg, got, floor)
			}
			if got > body {
				t.Errorf("muted %s on %s is %.2f:1, louder than the %.2f:1 body text", hexColor(muted), p.bg, got, body)
			}
			if p.dims && got >= body {
				t.Errorf("muted %s on %s is %.2f:1, no dimmer than the %.2f:1 body text", hexColor(muted), p.bg, got, body)
			}
		})
	}
}

func TestMutedColorKeepsContrastAt256Colors(t *testing.T) {
	// One Dark: the 24-bit fade clears 4.5:1, but its nearest 256-color neighbor doesn't.
	fg, bg := lipgloss.Color("#abb2bf"), lipgloss.Color("#282c34")
	muted := mutedColor(fg, bg, colorprofile.ANSI256)
	if got := contrastRatio(colorprofile.ANSI256.Convert(muted), bg); got < minTextContrast {
		t.Errorf("muted %s renders at %.2f:1 in 256 colors, want at least %.2f:1", hexColor(muted), got, minTextContrast)
	}
}

func TestMutedColorUnknownWithoutBothColors(t *testing.T) {
	white := lipgloss.Color("#ffffff")
	if c := mutedColor(nil, white, colorprofile.TrueColor); c != nil {
		t.Errorf("mutedColor(nil, bg) = %v, want nil", c)
	}
	if c := mutedColor(white, nil, colorprofile.TrueColor); c != nil {
		t.Errorf("mutedColor(fg, nil) = %v, want nil", c)
	}
}

func TestQueryColors(t *testing.T) {
	const da1 = "\x1b[?62;22c"
	cases := []struct {
		name, reply string
		fg, bg      string
	}{
		{"both answered", "\x1b]10;rgb:eeee/eeee/eeee\x1b\\\x1b]11;rgb:1e1e/3a3a/4a4a\x07" + da1, "#eeeeee", "#1e3a4a"},
		{"background only", "\x1b]11;rgb:0000/0000/0000\x07" + da1, "", "#000000"},
		{"color queries ignored", da1, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sent bytes.Buffer
			typed := strings.NewReader(tc.reply + "typed after")
			// One byte per read: replies split across reads must still parse.
			fg, bg := queryColors(iotest.OneByteReader(typed), &sent)
			if typed.Len() != len("typed after") {
				t.Errorf("read %d bytes past the device-attributes reply", len("typed after")-typed.Len())
			}
			if want := ansi.RequestForegroundColor + ansi.RequestBackgroundColor + ansi.RequestPrimaryDeviceAttributes; sent.String() != want {
				t.Errorf("sent %q, want %q", sent.String(), want)
			}
			if got := colorHex(fg); got != tc.fg {
				t.Errorf("fg = %q, want %q", got, tc.fg)
			}
			if got := colorHex(bg); got != tc.bg {
				t.Errorf("bg = %q, want %q", got, tc.bg)
			}
		})
	}
}

func TestSetMutedColorFallsBackToFaint(t *testing.T) {
	t.Cleanup(func() { setMutedColor(nil) })
	setMutedColor(lipgloss.Color("#9ba6ac"))
	if got := dimStyle.Render("x"); !strings.Contains(got, "38;2;155;166;172") {
		t.Errorf("dim text = %q, want the muted color", got)
	}
	setMutedColor(nil)
	if got := dimStyle.Render("x"); got != "\x1b[2mx\x1b[m" {
		t.Errorf("dim text = %q, want faint", got)
	}
}

func TestThinkingFallsBackToFaint(t *testing.T) {
	got := renderThinkingUncached("Some *reasoning*\n\n- a step", 60)
	if !strings.Contains(got, "\x1b[2;") {
		t.Fatalf("thinking = %q, want faint runs", got)
	}
	for _, seq := range stripANSI.FindAllString(got, -1) {
		if seq != "\x1b[m" && seq != "\x1b[0m" && !strings.HasPrefix(seq, "\x1b[2;") {
			t.Fatalf("thinking styles a run with %q, want it faint: %q", seq, got)
		}
	}
}

func colorHex(c color.Color) string {
	if c == nil {
		return ""
	}
	return hexColor(c)
}
