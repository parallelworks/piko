package tui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// EffortLevel is one stop on the /effort slider.
type EffortLevel struct {
	Value string // sent as the request's reasoning effort; empty sends nothing
	Label string
}

// effortVocabulary runs faster to smarter and must match the gateway's in cmd/ingress/internal/aiclient/effort.go.
var effortVocabulary = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// EffortSliderLevels offers every level for a model the platform doesn't know, which the gateway passes through.
func EffortSliderLevels(supported []string) []EffortLevel {
	levels := []EffortLevel{{Value: "", Label: "default"}}
	for _, v := range effortVocabulary {
		if len(supported) == 0 || slices.Contains(supported, v) {
			levels = append(levels, EffortLevel{Value: v, Label: v})
		}
	}
	return levels
}

// EffortChoices is the labels /effort accepts for a model, for usage and error text.
func EffortChoices(supported []string) []string {
	levels := EffortSliderLevels(supported)
	choices := make([]string, len(levels))
	for i, l := range levels {
		choices[i] = l.Label
	}
	return choices
}

// ParseEffort checks against the full vocabulary; callers check what the model supports.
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

// effortLevelsFor keeps an active level the model doesn't offer, so a reflexive enter can't reset it.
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

// effortIndex puts a level the slider doesn't offer on the default stop.
func effortIndex(value string, levels []EffortLevel) int {
	for i, l := range levels {
		if l.Value == value {
			return i
		}
	}
	return 0
}

// effortSurface is the /effort slider; at max its curtain also paints the status line.
type effortSurface struct {
	svc          ModelService
	levels       []EffortLevel
	cursor       int
	reduceMotion bool
	wavePhase    int // drives the max stop's curtain
	waveGen      int
}

func newEffortSurface(svc ModelService, reduceMotion bool) *effortSurface {
	current := svc.Effort()
	levels := effortLevelsFor(current, svc.SupportedEfforts())
	return &effortSurface{svc: svc, levels: levels, cursor: effortIndex(current, levels), reduceMotion: reduceMotion}
}

func (*effortSurface) id() string { return "effort" }

func (*effortSurface) bindings() []key.Binding { return effortKeys.all() }

func (e *effortSurface) update(msg tea.Msg) (surfaceResult, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return e.handleKey(msg)
	case effortWaveMsg:
		if msg.from != e || msg.gen != e.waveGen || !effortMaxSelected(e.cursor, e.levels) {
			return surfaceResult{}, nil
		}
		e.wavePhase++
		return surfaceResult{}, e.waveTick()
	}
	return surfaceResult{}, nil
}

func (e *effortSurface) handleKey(msg tea.KeyPressMsg) (surfaceResult, tea.Cmd) {
	switch {
	case key.Matches(msg, effortKeys.cancel):
		return surfaceResult{close: true}, nil
	case key.Matches(msg, effortKeys.lower):
		e.cursor = max(e.cursor-1, 0)
		return surfaceResult{}, e.armWave()
	case key.Matches(msg, effortKeys.raise):
		e.cursor = min(e.cursor+1, len(e.levels)-1)
		return surfaceResult{}, e.armWave()
	case key.Matches(msg, effortKeys.confirm):
		level := e.levels[e.cursor]
		e.svc.SetEffort(level.Value)
		e.svc.SaveEffortPreference(level.Value)
		return surfaceResult{close: true, intent: noticeMsg{text: "Effort set to " + level.Label, style: dimStyle}}, nil
	}
	return surfaceResult{}, nil
}

var (
	effortSelectedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true)
	effortMarkerStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("12"))
)

const effortWaveInterval = 80 * time.Millisecond

// effortWaveMsg names its slider: a reopened one starts its generations over.
type effortWaveMsg struct {
	from *effortSurface
	gen  int
}

var effortMaxChipStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#ffffff")).Background(lipgloss.Color("#6366f1")).Bold(true)

// effortCurtainColors ramp the banner's indigo to cyan in 28 steps, so rings shade smoothly and never reach black.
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

// effortCurtainHalfStyles paint two half-cell pixels per cell: ▀ in the top shade over the bottom one.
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

// auraHash is deterministic, so every curtain frame is a pure function of position and phase.
func auraHash(a, b int) int {
	h := a*374761393 + b*668265263
	h = (h ^ (h >> 13)) * 1274126177
	h ^= h >> 16
	return h & 0x7fffffff
}

// effortBurstTicks is how long the curtain blooms out from the marker before it settles.
const effortBurstTicks = 44

// effortBurstSpeed is the sweep radius's growth in pixels per tick.
const effortBurstSpeed = 3

// effortBurstFeather softens the bloom's edge, so it swells like a light instead of wiping.
const effortBurstFeather = 24.0

const (
	effortRippleWavelength = 18.0
	effortRippleSpeed      = 1.5
)

// curtainShade is a half-row pixel's shade, about square on a terminal cell, or -1 before the bloom reaches it.
func curtainShade(x, sub, originX, phase int) int {
	dx := float64(x - originX)
	dy := float64(sub) - 8.5 // the marker, mid panel row 4
	d := math.Sqrt(dx*dx + dy*dy)
	// Height counts double: the panel is far wider than tall, so a true circle would sweep as columns.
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

// curtainBlocks paints columns [x0,x1) of one panel row.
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

// curtainOver writes text onto the curtain; cells the bloom hasn't reached keep the fallback style.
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

func effortMaxSelected(cursor int, levels []EffortLevel) bool {
	return levels[cursor].Value == "max"
}

// armWave replays the burst on every landing on max; the new generation kills the old loop's tick.
func (e *effortSurface) armWave() tea.Cmd {
	if e.reduceMotion || !effortMaxSelected(e.cursor, e.levels) {
		return nil
	}
	e.wavePhase = 0
	e.waveGen++
	return e.waveTick()
}

func (e *effortSurface) waveTick() tea.Cmd {
	gen := e.waveGen
	return tea.Tick(effortWaveInterval, func(time.Time) tea.Msg { return effortWaveMsg{from: e, gen: gen} })
}

const effortLabelGap = 3

// effortLayout is the slider's width and its marker's column.
type effortLayout struct {
	col    int
	center int
}

func effortSliderLayout(cursor int, levels []EffortLevel) effortLayout {
	var lay effortLayout
	for i, l := range levels {
		n := utf8.RuneCountInString(l.Label)
		if i == cursor {
			lay.center = lay.col + n/2
		}
		lay.col += n
		if i < len(levels)-1 {
			lay.col += effortLabelGap
		}
	}
	return lay
}

// effortSliderRows are Faster/Smarter, the marker's rule and the labels, without the panel margin.
func effortSliderRows(cursor int, levels []EffortLevel) []string {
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

	return []string{header, rule, labels.String()}
}

const effortHint = "←/→ to adjust · enter to confirm · esc to cancel"

func (e *effortSurface) curtainGeometry(width int) (originX, phase int) {
	lay := effortSliderLayout(e.cursor, e.levels)
	originX = max((width-lay.col)/2, 2) + lay.center
	if e.reduceMotion {
		// A motionless frame should show the settled curtain, never mid-bloom.
		return originX, effortBurstTicks + 3
	}
	return originX, e.wavePhase
}

// paintStatus carries the max stop's curtain onto the status line, the panel's row 8.
func (e *effortSurface) paintStatus(line string, width int) string {
	if !effortMaxSelected(e.cursor, e.levels) {
		return line
	}
	originX, phase := e.curtainGeometry(width)
	plain := ansi.Strip(line)
	return curtainOver(plain, 0, 8, originX, phase, effortCurtainHintInk, statusBarStyle) +
		curtainBlocks(utf8.RuneCountInString(plain), width, 8, originX, phase)
}

func (e *effortSurface) view(width, _ int) string {
	return strings.TrimSuffix(e.panel(width), "\n")
}

// panel is the slider; with max highlighted the curtain washes all of it below the rule.
func (e *effortSurface) panel(width int) string {
	rows := effortSliderRows(e.cursor, e.levels)
	sliderW := lipgloss.Width(rows[len(rows)-1])
	pad := max((width-sliderW)/2, 2)

	if !effortMaxSelected(e.cursor, e.levels) {
		var body strings.Builder
		body.WriteString("\n")
		for _, r := range rows {
			body.WriteString(strings.Repeat(" ", pad) + r + "\n")
		}
		body.WriteString("\n")
		return panelView("Effort", body.String(), effortHint, width)
	}

	originX, phase := e.curtainGeometry(width)
	lay := effortSliderLayout(e.cursor, e.levels)
	// From the wash's geometry, so the labels and the ripple origin can't drift apart.
	pad = originX - lay.center

	var b strings.Builder
	b.WriteString(panelRule(width) + "\n")
	b.WriteString(curtainBlocks(0, width, 0, originX, phase) + "\n")
	b.WriteString(curtainOver("Effort", 0, 1, originX, phase, effortCurtainTitleInk, boldStyle))
	b.WriteString(curtainBlocks(len("Effort"), width, 1, originX, phase) + "\n")
	// Rows 2..6 are body, with the slider on rows 3..5 and the marker on row 4.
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
			for i, l := range e.levels {
				if i == e.cursor {
					b.WriteString(effortMaxChipStyle.Render(l.Label))
				} else {
					b.WriteString(curtainOver(l.Label, x, row, originX, phase, effortCurtainLabelInk, dimStyle))
				}
				x += utf8.RuneCountInString(l.Label)
				if i < len(e.levels)-1 {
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
