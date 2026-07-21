package tui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// EffortLevel is one stop on the /effort slider.
type EffortLevel struct {
	Value string // sent as the request's reasoning effort; empty sends nothing
	Label string
}

// effortVocabulary is the platform's normalized effort vocabulary, ordered
// faster → smarter. Must stay in sync with the gateway's catalog vocabulary
// in cmd/ingress/internal/aiclient/effort.go.
var effortVocabulary = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// EffortSliderLevels builds the slider stops for a model: the provider-default
// stop plus the levels the platform reports the model supports. A model
// without capability data gets the full vocabulary; the gateway passes unknown
// models through and the provider answers.
func EffortSliderLevels(supported []string) []EffortLevel {
	levels := []EffortLevel{{Value: "", Label: "default"}}
	for _, v := range effortVocabulary {
		if len(supported) == 0 || slices.Contains(supported, v) {
			levels = append(levels, EffortLevel{Value: v, Label: v})
		}
	}
	return levels
}

// EffortChoices lists the valid choice labels for a model, for usage and
// error text.
func EffortChoices(supported []string) []string {
	levels := EffortSliderLevels(supported)
	choices := make([]string, len(levels))
	for i, l := range levels {
		choices[i] = l.Label
	}
	return choices
}

// ParseEffort canonicalizes a user-typed effort level against the full
// vocabulary; per-model support is checked separately.
func ParseEffort(s string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(s))
	if v == "default" {
		return "", true
	}
	if slices.Contains(effortVocabulary, v) {
		return v, true
	}
	return "", false
}

// EffortDisplay names an effort value for user-facing text.
func EffortDisplay(value string) string {
	if value == "" {
		return "default"
	}
	return value
}

// effortLevelsFor builds the slider stops for opening the picker: the model's
// stops, with the active value inserted in vocabulary order when the model's
// set doesn't offer it, so the slider always represents the configured level
// and a reflexive enter can't silently reset it to default.
func effortLevelsFor(current string, supported []string) []EffortLevel {
	levels := EffortSliderLevels(supported)
	if current == "" || effortIndex(current, levels) != 0 {
		return levels
	}
	ci := slices.Index(effortVocabulary, current)
	if ci < 0 {
		return levels
	}
	at := len(levels)
	for i, l := range levels[1:] {
		if slices.Index(effortVocabulary, l.Value) > ci {
			at = i + 1
			break
		}
	}
	return slices.Insert(levels, at, EffortLevel{Value: current, Label: current})
}

// effortIndex maps a stored effort value to its slider stop; values the
// current model's slider doesn't offer land on the default stop.
func effortIndex(value string, levels []EffortLevel) int {
	for i, l := range levels {
		if l.Value == value {
			return i
		}
	}
	return 0
}

var (
	effortSelectedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true)
	effortMarkerStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("12"))
)

// The max stop channels ultracode while highlighted: an indigo curtain
// washes over the whole panel — title, hint, and slider text composited
// straight onto it — with luminance ripples radiating out from the marker,
// and the max label becomes an inverse blue chip. With reduce-motion on,
// one frame renders and holds still.
const effortWaveInterval = 80 * time.Millisecond

type effortWaveMsg struct{ gen int }

var effortMaxChipStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#ffffff")).Background(lipgloss.Color("#6366f1")).Bold(true)

// effortCurtainColors run the logo's banner gradient (indigo #6366f1 down
// to cyan #22d3ee) as a luminance ramp: deep indigo troughs rising to cyan
// ring crests. The ramp is interpolated to 28 steps so ring transitions
// shade smoothly instead of posterizing; the floor stays clearly visible so
// the wash never drops to black.
var effortCurtainColors = func() []string {
	anchors := [][3]int{
		{0x17, 0x1a, 0x40},
		{0x2e, 0x39, 0x82},
		{0x46, 0x61, 0xc4},
		{0x4a, 0x87, 0xdd},
		{0x22, 0xd3, 0xee},
	}
	const steps = 28
	colors := make([]string, steps)
	for i := range steps {
		t := float64(i) / (steps - 1) * float64(len(anchors)-1)
		a := min(int(t), len(anchors)-2)
		f := t - float64(a)
		c0, c1 := anchors[a], anchors[a+1]
		colors[i] = fmt.Sprintf("#%02x%02x%02x",
			c0[0]+int(float64(c1[0]-c0[0])*f),
			c0[1]+int(float64(c1[1]-c0[1])*f),
			c0[2]+int(float64(c1[2]-c0[2])*f))
	}
	return colors
}()

// effortCurtainHalfStyles renders one column of two vertical half-cell
// pixels: ▀ with the top shade as foreground and the bottom as background.
var effortCurtainHalfStyles = func() [][]lipgloss.Style {
	styles := make([][]lipgloss.Style, len(effortCurtainColors))
	for t, tc := range effortCurtainColors {
		styles[t] = make([]lipgloss.Style, len(effortCurtainColors))
		for bi, bc := range effortCurtainColors {
			styles[t][bi] = lipgloss.NewStyle().Foreground(lipgloss.Color(tc)).Background(lipgloss.Color(bc))
		}
	}
	return styles
}()

var (
	effortCurtainTitleInk = curtainStyles(func(s lipgloss.Style, c string) lipgloss.Style {
		return s.Background(lipgloss.Color(c)).Foreground(lipgloss.Color("#ffffff")).Bold(true)
	})
	effortCurtainHintInk = curtainStyles(func(s lipgloss.Style, c string) lipgloss.Style {
		return s.Background(lipgloss.Color(c)).Foreground(lipgloss.Color("#ffffff"))
	})
	effortCurtainLabelInk = curtainStyles(func(s lipgloss.Style, c string) lipgloss.Style {
		return s.Background(lipgloss.Color(c)).Foreground(lipgloss.Color("#dcddfb"))
	})
	effortCurtainBrightInk = curtainStyles(func(s lipgloss.Style, c string) lipgloss.Style {
		return s.Background(lipgloss.Color(c)).Foreground(lipgloss.Color("#ffffff")).Bold(true)
	})
)

func curtainStyles(apply func(lipgloss.Style, string) lipgloss.Style) []lipgloss.Style {
	styles := make([]lipgloss.Style, len(effortCurtainColors))
	for i, c := range effortCurtainColors {
		styles[i] = apply(lipgloss.NewStyle(), c)
	}
	return styles
}

// auraHash is a deterministic integer mix so every frame of the curtain is a
// pure function of position and phase.
func auraHash(a, b int) int {
	h := a*374761393 + b*668265263
	h = (h ^ (h >> 13)) * 1274126177
	h ^= h >> 16
	return h & 0x7fffffff
}

// effortBurstTicks is how long the landing sweep lasts: the curtain blooms
// radially out from the marker, then settles into its drift.
const effortBurstTicks = 44

// effortBurstSpeed is the sweep radius's growth in pixels per tick.
const effortBurstSpeed = 3

// effortBurstFeather is the width of the bloom's soft leading edge: cells
// fade up from the floor over this many pixels behind the front, so the
// bloom swells like a light source instead of wiping.
const effortBurstFeather = 24.0

const (
	effortRippleWavelength = 18.0
	effortRippleSpeed      = 1.5
)

// curtainShade picks one half-cell pixel's ripple shade: luminance rings
// radiating out from the marker, fading with distance, with a touch of
// static grain so the rings read organic rather than geometric. Coordinates
// are columns by half-rows — roughly square pixels on ~2:1 terminal cells —
// with the marker at (originX, sub-row 8.5, the middle of panel row 4).
// Returns -1 outside the landing sweep radius.
func curtainShade(x, sub, originX, phase int) int {
	dx := float64(x - originX)
	dy := float64(sub) - 8.5
	d := math.Sqrt(dx*dx + dy*dy)
	// The reveal weights vertical distance double: the panel is far wider
	// than tall, so a true circle outgrows the height almost immediately and
	// the remaining sweep reads as columns. The gentle ellipse plus the
	// feathered edge keeps the bloom reading round.
	reveal := 1.0
	if phase < effortBurstTicks {
		gd := math.Sqrt(dx*dx + dy*dy*4)
		r := float64((phase + 1) * effortBurstSpeed)
		if gd >= r {
			return -1
		}
		reveal = min((r-gd)/effortBurstFeather, 1)
	}
	wave := 0.5 + 0.5*math.Sin((d-float64(phase)*effortRippleSpeed)/effortRippleWavelength*2*math.Pi)
	envelope := max(1-d/170, 0.3)
	grain := (float64(auraHash(x, 53*sub)%1024)/1024 - 0.5) * 0.015
	v := min(max(envelope*(0.32+0.6*wave)*reveal+grain, 0), 0.999)
	return int(v * float64(len(effortCurtainColors)))
}

// curtainBlocks renders columns [x0,x1) of one panel row as half-block
// pixel pairs.
func curtainBlocks(x0, x1, row, originX, phase int) string {
	var b strings.Builder
	for x := x0; x < x1; x++ {
		top := curtainShade(x, 2*row, originX, phase)
		bottom := curtainShade(x, 2*row+1, originX, phase)
		if top < 0 || bottom < 0 {
			b.WriteByte(' ')
		} else {
			b.WriteString(effortCurtainHalfStyles[top][bottom].Render("▀"))
		}
	}
	return b.String()
}

// curtainOver renders text starting at column x0 of one panel row with the
// curtain (its top half-cell shade) as the background. Cells the bloom has
// not reached keep the text's normal style via fallback, so text only
// changes color once the wash actually arrives behind it.
func curtainOver(text string, x0, row, originX, phase int, ink []lipgloss.Style, fallback lipgloss.Style) string {
	var b strings.Builder
	x := x0
	for _, r := range text {
		if s := curtainShade(x, 2*row, originX, phase); s < 0 {
			b.WriteString(fallback.Render(string(r)))
		} else {
			b.WriteString(ink[s].Render(string(r)))
		}
		x++
	}
	return b.String()
}

// effortMaxSelected reports whether the highlighted stop is the max level.
func effortMaxSelected(cursor int, levels []EffortLevel) bool {
	return cursor >= 0 && cursor < len(levels) && levels[cursor].Value == "max"
}

// armEffortWave starts the wave tick loop when the slider sits on max,
// rewinding the phase so every landing replays the transformation burst.
// Re-arming bumps the generation so a superseded loop's next tick dies.
func (m *FSModel) armEffortWave() tea.Cmd {
	if m.reduceMotion || !effortMaxSelected(m.effortCursor, m.effortLevels) {
		return nil
	}
	m.effortWavePhase = 0
	m.effortWaveGen++
	return m.effortWaveTick()
}

func (m *FSModel) effortWaveTick() tea.Cmd {
	gen := m.effortWaveGen
	return tea.Tick(effortWaveInterval, func(time.Time) tea.Msg { return effortWaveMsg{gen: gen} })
}

const effortLabelGap = 3

// effortLayout is the slider's column geometry: each stop's start column,
// the total width, and the selection marker's column.
type effortLayout struct {
	starts []int
	col    int
	center int
}

func effortSliderLayout(cursor int, levels []EffortLevel) effortLayout {
	starts := make([]int, len(levels))
	col := 0
	for i, l := range levels {
		starts[i] = col
		col += utf8.RuneCountInString(l.Label)
		if i < len(levels)-1 {
			col += effortLabelGap
		}
	}
	return effortLayout{starts, col, starts[cursor] + utf8.RuneCountInString(levels[cursor].Label)/2}
}

// effortSliderRows renders the slider's three rows — the Faster/Smarter
// header, the rule with the selection marker, and the stop labels — without
// the panel margin, plus the marker's column. A highlighted max stop renders
// as an inverse violet chip.
func effortSliderRows(cursor int, levels []EffortLevel) ([]string, int) {
	lay := effortSliderLayout(cursor, levels)

	var labels strings.Builder
	for i, l := range levels {
		switch {
		case i == cursor && effortMaxSelected(cursor, levels):
			labels.WriteString(effortMaxChipStyle.Render(l.Label))
		case i == cursor:
			labels.WriteString(effortSelectedStyle.Render(l.Label))
		default:
			labels.WriteString(dimStyle.Render(l.Label))
		}
		if i < len(levels)-1 {
			labels.WriteString(strings.Repeat(" ", effortLabelGap))
		}
	}

	header := "Faster" + strings.Repeat(" ", max(lay.col-len("Faster")-len("Smarter"), 1)) + "Smarter"

	rule := dimStyle.Render(strings.Repeat("─", lay.center)) +
		effortMarkerStyle.Render("▲") +
		dimStyle.Render(strings.Repeat("─", max(lay.col-lay.center-1, 0)))

	return []string{header, rule, labels.String()}, lay.center
}

const effortHint = "←/→ to adjust · enter to confirm · esc to cancel"

// effortCurtainGeometry resolves the wash's ripple origin and animation
// phase for the current slider state.
func (c composer) effortCurtainGeometry(width int) (originX, phase int) {
	levels := c.effortLevels
	if len(levels) == 0 {
		levels = EffortSliderLevels(nil)
	}
	lay := effortSliderLayout(c.effortCursor, levels)
	originX = max((width-lay.col)/2, 2) + lay.center
	phase = c.effortWavePhase
	if c.reduceMotion {
		// A motionless frame should show the settled curtain, never mid-bloom.
		phase = effortBurstTicks + 3
	}
	return originX, phase
}

// effortCurtainActive reports whether the max wash is on screen, so the
// footer can extend it over the status line.
func (m *FSModel) effortCurtainActive() bool {
	return m.state == stateEffortSelect && effortMaxSelected(m.effortCursor, m.effortLevels)
}

// effortWashedStatusLine repaints the status line onto the curtain's bottom
// row (panel row 8) so the wash reaches the footer's last line.
func (m *FSModel) effortWashedStatusLine() string {
	originX, phase := m.effortCurtainGeometry(m.width)
	plain := ansi.Strip(m.statusLine())
	return curtainOver(plain, 0, 8, originX, phase, effortCurtainHintInk, statusBarStyle) +
		curtainBlocks(utf8.RuneCountInString(plain), m.width, 8, originX, phase)
}

// effortView renders the /effort slider as a footer panel. With max
// highlighted, the whole panel below the rule — title, hint, and slider
// rows included — is washed by the ultracode curtain, opened by the landing
// sweep.
func (c composer) effortView(width int) string {
	levels := c.effortLevels
	if len(levels) == 0 {
		levels = EffortSliderLevels(nil)
	}
	rows, _ := effortSliderRows(c.effortCursor, levels)
	sliderW := lipgloss.Width(rows[len(rows)-1])
	pad := max((width-sliderW)/2, 2)

	if !effortMaxSelected(c.effortCursor, levels) {
		var body strings.Builder
		body.WriteString("\n")
		for _, r := range rows {
			body.WriteString(strings.Repeat(" ", pad) + r + "\n")
		}
		body.WriteString("\n")
		return panelView("Effort", body.String(), effortHint, width)
	}

	originX, phase := c.effortCurtainGeometry(width)
	lay := effortSliderLayout(c.effortCursor, levels)
	// Derived from the shared geometry so the label layout and the wash origin
	// can never drift apart.
	pad = originX - lay.center

	var b strings.Builder
	b.WriteString(panelRule(width) + "\n")
	b.WriteString(curtainBlocks(0, width, 0, originX, phase) + "\n")
	b.WriteString(curtainOver("Effort", 0, 1, originX, phase, effortCurtainTitleInk, boldStyle))
	b.WriteString(curtainBlocks(len("Effort"), width, 1, originX, phase) + "\n")
	// Body rows at panel rows 2..6 with the slider composited straight onto
	// the curtain on rows 3..5, the marker on row 4.
	for row := 2; row <= 6; row++ {
		switch row {
		case 3:
			b.WriteString(curtainBlocks(0, pad, row, originX, phase))
			b.WriteString(curtainOver("Faster", pad, row, originX, phase, effortCurtainBrightInk, lipgloss.NewStyle()))
			b.WriteString(curtainBlocks(pad+len("Faster"), pad+lay.col-len("Smarter"), row, originX, phase))
			b.WriteString(curtainOver("Smarter", pad+lay.col-len("Smarter"), row, originX, phase, effortCurtainBrightInk, lipgloss.NewStyle()))
			b.WriteString(curtainBlocks(pad+lay.col, width, row, originX, phase))
		case 4:
			b.WriteString(curtainBlocks(0, pad, row, originX, phase))
			b.WriteString(curtainOver(strings.Repeat("─", lay.center), pad, row, originX, phase, effortCurtainLabelInk, dimStyle))
			b.WriteString(curtainOver("▲", pad+lay.center, row, originX, phase, effortCurtainBrightInk, effortMarkerStyle))
			b.WriteString(curtainOver(strings.Repeat("─", max(lay.col-lay.center-1, 0)), pad+lay.center+1, row, originX, phase, effortCurtainLabelInk, dimStyle))
			b.WriteString(curtainBlocks(pad+lay.col, width, row, originX, phase))
		case 5:
			b.WriteString(curtainBlocks(0, pad, row, originX, phase))
			x := pad
			for i, l := range levels {
				if i == c.effortCursor {
					b.WriteString(effortMaxChipStyle.Render(l.Label))
				} else {
					b.WriteString(curtainOver(l.Label, x, row, originX, phase, effortCurtainLabelInk, dimStyle))
				}
				x += utf8.RuneCountInString(l.Label)
				if i < len(levels)-1 {
					b.WriteString(curtainBlocks(x, x+effortLabelGap, row, originX, phase))
					x += effortLabelGap
				}
			}
			b.WriteString(curtainBlocks(x, width, row, originX, phase))
		default:
			b.WriteString(curtainBlocks(0, width, row, originX, phase))
		}
		b.WriteString("\n")
	}
	hint := "  " + effortHint
	b.WriteString(curtainOver(hint, 0, 7, originX, phase, effortCurtainHintInk, dimStyle))
	b.WriteString(curtainBlocks(utf8.RuneCountInString(hint), width, 7, originX, phase) + "\n")
	return b.String()
}
