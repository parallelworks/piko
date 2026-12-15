package tui

import (
	"fmt"
	"image/color"
	"io"
	"math"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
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
	// bandContrast sets a user message's band apart from the background without competing with its text.
	bandContrast = 1.5
	// colorQueryTimeout only bounds a terminal that answers neither the color queries nor device attributes.
	colorQueryTimeout = 2 * time.Second
	// themeAsks and themeAskDelay bound the wait for a terminal that reports a theme switch before its colors change.
	themeAsks     = 5
	themeAskDelay = 100 * time.Millisecond
)

var (
	// termFg and termBg are the terminal's default colors, nil until it reports them.
	termFg, termBg color.Color
	termProfile    colorprofile.Profile
	// termBand is the band's background drawn from the terminal's colors, empty until they're known or without truecolor.
	termBand string
	// themeReports is the terminal theme reports are on for, nil while they're off.
	themeReports *os.File
	// themeGen counts the color changes useTerminalColors applied, for renders cached across one.
	themeGen int
)

// DetectColorScheme reads the terminal's colors. Call it before anything renders: inputs keep the styles they're built with.
func DetectColorScheme() {
	termProfile = colorprofile.Detect(os.Stdout, os.Environ())
	useTerminalColors(terminalColors(os.Stdin, os.Stdout))
}

// useTerminalColors restyles for the terminal's colors, keeping any it didn't report, and says whether anything changed.
func useTerminalColors(fg, bg color.Color) bool {
	if fg == nil {
		fg = termFg
	}
	if bg == nil {
		bg = termBg
	}
	var muted color.Color
	if termProfile >= colorprofile.ANSI256 {
		muted = mutedColor(fg, bg, termProfile)
	}
	dark := uv.BackgroundColorEvent{Color: bg}.IsDark()
	if dark == mdDark && sameColor(fg, termFg) && sameColor(bg, termBg) && sameColor(muted, mutedFg) {
		return false
	}
	termFg, termBg, mdDark = fg, bg, dark
	themeGen++
	termBand = ""
	// Truecolor only: the 256-color palette's nearest entry to a bluish gray can be a saturated cube color, such as teal.
	if fg != nil && bg != nil && termProfile == colorprofile.TrueColor {
		r, g, b, _ := lift(bg, fg, 5, bandContrast, termProfile).RGBA()
		termBand = fmt.Sprintf("\x1b[48;2;%d;%d;%dm", r>>8, g>>8, b>>8)
	}
	setMutedColor(muted)
	resetMarkdownRenderers()
	return true
}

// askTerminalColors asks for the foreground first, so its reply lands before the background's, which applies both.
func askTerminalColors() tea.Cmd {
	return tea.Sequence(tea.RequestForegroundColor, tea.RequestBackgroundColor)
}

// ReportThemeChanges asks the terminal to say when it switches between light and dark, returning the call that stops it.
func ReportThemeChanges(f *os.File) (stop func()) {
	if !writeVT(f, ansi.SetModeLightDark) {
		return func() {}
	}
	themeReports = f
	return func() {
		writeVT(f, ansi.ResetModeLightDark)
		themeReports = nil
	}
}

func writeVT(f *os.File, seq string) bool {
	return withVT(f, func() { _, _ = io.WriteString(f, seq) })
}

// execProcess is tea.ExecProcess with theme reports paused for cmd, asking for the colors after in case the theme switched meanwhile.
func execProcess(cmd *exec.Cmd, fn tea.ExecCallback) tea.Cmd {
	return tea.Sequence(tea.Exec(&themeQuietCmd{Cmd: cmd}, fn), askTerminalColors())
}

// themeQuietCmd keeps theme reports, which cmd would read as typed input, off while it runs, and turns them on after in case cmd reset them.
type themeQuietCmd struct {
	*exec.Cmd
}

func (c *themeQuietCmd) SetStdin(r io.Reader) {
	if c.Stdin == nil {
		c.Stdin = r
	}
}

func (c *themeQuietCmd) SetStdout(w io.Writer) {
	if c.Stdout == nil {
		c.Stdout = w
	}
}

func (c *themeQuietCmd) SetStderr(w io.Writer) {
	if c.Stderr == nil {
		c.Stderr = w
	}
}

func (c *themeQuietCmd) Run() error {
	f := themeReports
	if f == nil {
		return c.Cmd.Run()
	}
	writeVT(f, ansi.ResetModeLightDark)
	defer writeVT(f, ansi.SetModeLightDark)
	return c.Cmd.Run()
}

// bandSGR is the background a user message's band is painted in: a step off the terminal's own background when it is known.
func bandSGR() string {
	if termBand != "" {
		return termBand
	}
	if mdDark {
		return "\x1b[48;5;237m"
	}
	return "\x1b[48;5;253m"
}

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
	withVT(out, func() { fg, bg = queryColors(rd, out) })
	return fg, bg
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
	return lift(bg, fg, 100-mutedFade, minTextContrast, profile)
}

// lift moves bg toward fg in 5% steps from startPct until, as profile draws it, it has contrast against bg.
func lift(bg, fg color.Color, startPct int, contrast float64, profile colorprofile.Profile) color.Color {
	for pct := startPct; pct < 100; pct += 5 {
		if c := mix(bg, fg, float64(pct)/100); contrastRatio(profile.Convert(c), bg) >= contrast {
			return c
		}
	}
	return fg
}

func sameColor(a, b color.Color) bool {
	if a == nil || b == nil {
		return a == b
	}
	ar, ag, ab, aa := a.RGBA()
	br, bg, bb, ba := b.RGBA()
	return ar == br && ag == bg && ab == bb && aa == ba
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
