package tui

import (
	"fmt"
	"image/color"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

const (
	// minTextContrast is WCAG AA for body text, the floor secondary text keeps against the background.
	minTextContrast = 4.5
	// mutedFade is how far secondary text starts from the foreground toward the background, in percent.
	mutedFade = 40
	// colorQueryTimeout only bounds a terminal that answers neither the color queries nor device attributes.
	colorQueryTimeout = 2 * time.Second
)

// terminalColors asks the terminal for its default foreground and background, nil for any it doesn't report.
func terminalColors(in, out *os.File) (fg, bg color.Color) {
	if !term.IsTerminal(int(in.Fd())) || !term.IsTerminal(int(out.Fd())) {
		return nil, nil
	}
	state, err := term.MakeRaw(int(in.Fd()))
	if err != nil {
		return nil, nil
	}
	defer term.Restore(int(in.Fd()), state) //nolint:errcheck
	rd, err := uv.NewCancelReader(in)
	if err != nil {
		return nil, nil
	}
	defer rd.Close()
	timer := time.AfterFunc(colorQueryTimeout, func() { rd.Cancel() })
	defer timer.Stop()
	return queryColors(rd, out)
}

// queryColors ends at the device-attributes reply every terminal sends, so a terminal
// that ignores the color queries costs one round trip rather than the timeout.
func queryColors(in io.Reader, out io.Writer) (fg, bg color.Color) {
	if _, err := io.WriteString(out, ansi.RequestForegroundColor+ansi.RequestBackgroundColor+ansi.RequestPrimaryDeviceAttributes); err != nil {
		return nil, nil
	}
	pa := ansi.GetParser()
	defer ansi.PutParser(pa)
	var pending []byte
	buf := make([]byte, 256)
	for {
		n, err := in.Read(buf)
		pending = append(pending, buf[:n]...)
		for len(pending) > 0 {
			// Decoded whole each time: carrying the decoder's state across reads drops a split reply's terminator.
			seq, _, read, state := ansi.DecodeSequence(pending, ansi.NormalState, pa)
			if state != ansi.NormalState || read == 0 {
				break
			}
			pending = pending[read:]
			switch {
			case ansi.HasOscPrefix(seq) && (pa.Command() == 10 || pa.Command() == 11):
				if _, spec, ok := strings.Cut(string(pa.Data()), ";"); ok {
					if pa.Command() == 10 {
						fg = ansi.XParseColor(spec)
					} else {
						bg = ansi.XParseColor(spec)
					}
				}
			case ansi.HasCsiPrefix(seq) && pa.Command() == ansi.Command('?', 0, 'c'):
				return fg, bg
			}
		}
		if err != nil {
			return fg, bg
		}
	}
}

// mutedColor fades fg toward bg for secondary text, backing off until it clears
// minTextContrast as profile renders it; it is fg itself when even fg doesn't.
func mutedColor(fg, bg color.Color, profile colorprofile.Profile) color.Color {
	if fg == nil || bg == nil {
		return nil
	}
	for fade := mutedFade; fade > 0; fade -= 5 {
		if c := mix(fg, bg, float64(fade)/100); contrastRatio(profile.Convert(c), bg) >= minTextContrast {
			return c
		}
	}
	return fg
}

// mix moves a toward b by t, in sRGB.
func mix(a, b color.Color, t float64) color.Color {
	r1, g1, b1, _ := a.RGBA()
	r2, g2, b2, _ := b.RGBA()
	ch := func(x, y uint32) uint8 {
		return uint8(math.Round(float64(x>>8)*(1-t) + float64(y>>8)*t))
	}
	return color.RGBA{R: ch(r1, r2), G: ch(g1, g2), B: ch(b1, b2), A: 0xff}
}

// contrastRatio is the WCAG contrast ratio between two colors, from 1 to 21.
func contrastRatio(a, b color.Color) float64 {
	la, lb := relativeLuminance(a), relativeLuminance(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

func relativeLuminance(c color.Color) float64 {
	r, g, b, _ := c.RGBA()
	lin := func(v uint32) float64 {
		s := float64(v>>8) / 255
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b)
}

func hexColor(c color.Color) string {
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
}
