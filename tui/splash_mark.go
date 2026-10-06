package tui

import (
	"image/color"
	"math"
	"sync"
)

// markStroke is one centerline piece of a stroked logo, in its SVG's 64.29-unit viewBox with y down.
type markStroke struct {
	from, to     [2]float64
	center       [2]float64
	radius       float64 // zero for a segment
	start, sweep float64 // with y down, a positive sweep runs clockwise
	width        float64
}

func markSeg(width, x0, y0, x1, y1 float64) markStroke {
	return markStroke{from: [2]float64{x0, y0}, to: [2]float64{x1, y1}, width: width}
}

func markArc(width, cx, cy, r, start, sweep float64) markStroke {
	return markStroke{center: [2]float64{cx, cy}, radius: r, start: start, sweep: sweep, width: width}
}

// The Parallel Works mark from packages/web/public/assets/images/logo-notext.svg, with the favicon's round caps.
var pwMark = []markStroke{
	markArc(3.2, 32.145, 32.145, 30.54, 0, 2*math.Pi),
	markSeg(3.2, 17.27, 58.12, 17.27, 32.12),
	markArc(3.2, 32.14, 32.12, 14.87, math.Pi, 1.5*math.Pi),
	markSeg(3.2, 32.14, 46.99, 24.89, 46.99),
	markSeg(3.2, 9.25, 52.35, 9.25, 32.14),
	markArc(3.2, 32.14, 32.14, 22.89, math.Pi, 1.5*math.Pi),
	markSeg(3.2, 32.14, 55.03, 24.89, 55.03),
	markSeg(3.2, 24.89, 55.03, 24.89, 32.14),
	markArc(3.2, 32.14, 32.14, 7.25, math.Pi, 1.5*math.Pi),
	markSeg(3.2, 32.14, 39.39, 26.14, 39.39),
}

// codeMark is the same ring around a </> for pw code.
var codeMark = []markStroke{
	markArc(3.2, 32.145, 32.145, 30.54, 0, 2*math.Pi),
	markSeg(3.8, 21.5, 22.5, 12.8, 32.14),
	markSeg(3.8, 12.8, 32.14, 21.5, 41.8),
	markSeg(3.8, 42.8, 22.5, 51.5, 32.14),
	markSeg(3.8, 51.5, 32.14, 42.8, 41.8),
	markSeg(3.8, 35.6, 20.3, 28.7, 44),
}

const (
	splashGrid = 160
	// The ring's outer edge sits at 1; the margin keeps the bevel's gradient off the grid's border.
	splashExtent = 1.08
	splashStep   = 2 * splashExtent / (splashGrid - 1)
	markHalfBox  = 64.29 / 2
)

func (s markStroke) distance(x, y float64) float64 {
	if s.radius == 0 {
		dx, dy := s.to[0]-s.from[0], s.to[1]-s.from[1]
		t := ((x-s.from[0])*dx + (y-s.from[1])*dy) / (dx*dx + dy*dy)
		t = min(max(t, 0), 1)
		return math.Hypot(x-s.from[0]-t*dx, y-s.from[1]-t*dy)
	}
	dx, dy := x-s.center[0], y-s.center[1]
	a := math.Atan2(dy, dx) - s.start
	if a -= 2 * math.Pi * math.Floor(a/(2*math.Pi)); a <= s.sweep {
		return math.Abs(math.Hypot(dx, dy) - s.radius)
	}
	end := s.start + s.sweep
	return min(
		math.Hypot(dx-s.radius*math.Cos(s.start), dy-s.radius*math.Sin(s.start)),
		math.Hypot(dx-s.radius*math.Cos(end), dy-s.radius*math.Sin(end)),
	)
}

// markField is the mark's signed distance, scaled so the ring's outer edge is 1 and positive inside a stroke.
func markField(strokes []markStroke) []float32 {
	field := make([]float32, splashGrid*splashGrid)
	for row := range splashGrid {
		y := (float64(row)*splashStep-splashExtent)*markHalfBox + markHalfBox
		for col := range splashGrid {
			x := (float64(col)*splashStep-splashExtent)*markHalfBox + markHalfBox
			d := math.Inf(1)
			for _, s := range strokes {
				d = min(d, s.distance(x, y)-s.width/2)
			}
			field[row*splashGrid+col] = float32(-d / markHalfBox)
		}
	}
	return field
}

var splashFields = sync.OnceValue(func() [2][]float32 {
	return [2][]float32{markField(pwMark), markField(codeMark)}
})

// splashPose places the coin: turn spins it about the vertical axis, blend morphs the front mark (0) into the back (1).
type splashPose struct {
	turn  float64
	tilt  float64
	blend float64
}

type splashCell struct {
	dots uint8
	rgb  [3]uint8
}

type splashRGB [3]float64

func (c splashRGB) lightness() float64 {
	return (max(c[0], c[1], c[2]) + min(c[0], c[1], c[2])) / 510
}

// splashLight tints the mark with the banner's indigo-to-cyan ramp and lights it from the upper left.
type splashLight struct {
	bg      splashRGB
	from    splashRGB
	to      splashRGB
	shadow  float64
	gloss   splashRGB
	opacity float64
}

func newSplashLight(bg color.Color, opacity float64) splashLight {
	l := splashLight{
		bg:      splashRGB{10, 12, 20},
		from:    splashRGB{99, 102, 241},
		to:      splashRGB{34, 211, 238},
		shadow:  0.22,
		gloss:   splashRGB{236, 246, 255},
		opacity: opacity,
	}
	if bg != nil {
		r, g, b, _ := bg.RGBA()
		l.bg = splashRGB{float64(r >> 8), float64(g >> 8), float64(b >> 8)}
	}
	// On a light terminal the cyan end washes out and white gloss vanishes, so ink darker.
	if l.bg.lightness() > 0.5 {
		l.from = splashRGB{67, 56, 202}
		l.to = splashRGB{14, 116, 144}
		l.shadow = 0.55
		l.gloss = splashRGB{30, 27, 75}
	}
	return l
}

// shade lights a surface point; u runs 0 to 1 across the mark, top left to bottom right, like the favicon's gradient.
func (l splashLight) shade(n [3]float64, u float64) splashRGB {
	const lx, ly, lz = -0.48, -0.60, 0.64
	diffuse := max(n[0]*lx+n[1]*ly+n[2]*lz, 0)
	// Half vector between the light and a viewer straight down the z axis.
	const hx, hy, hz = -0.267, -0.334, 0.904
	gloss := math.Pow(max(n[0]*hx+n[1]*hy+n[2]*hz, 0), 14) * 0.9
	rim := math.Pow(1-min(math.Abs(n[2]), 1), 2) * max(n[0]*0.8-n[1]*0.4, 0) * 0.7
	var out splashRGB
	for i := range out {
		albedo := l.from[i] + (l.to[i]-l.from[i])*u
		lit := albedo*(l.shadow+(1-l.shadow)*diffuse) + l.to[i]*rim
		lit += (l.gloss[i] - lit) * gloss
		out[i] = l.bg[i] + (min(max(lit, 0), 255)-l.bg[i])*l.opacity
	}
	return out
}

// splashRenderer extrudes the mark into a beveled slab and splats it into braille dots, two by four per cell.
type splashRenderer struct {
	shape []float32
	depth []float32
	color []splashRGB
	cells []splashCell
}

const (
	splashHalfDepth = 0.1
	splashBevel     = 0.05
	// Margin past the ring for perspective and the tilt, as a fraction of the stage.
	splashFit = 1.14
)

var splashDotBits = [8]uint8{0x01, 0x08, 0x02, 0x10, 0x04, 0x20, 0x40, 0x80}

func (r *splashRenderer) frame(cols, rows int, pose splashPose, light splashLight) []splashCell {
	fields := splashFields()
	dotCols, dotRows := cols*2, rows*4
	if n := dotCols * dotRows; len(r.depth) < n {
		r.depth = make([]float32, n)
		r.color = make([]splashRGB, n)
	}
	r.depth = r.depth[:dotCols*dotRows]
	for i := range r.depth {
		r.depth[i] = float32(math.Inf(-1))
	}
	if r.shape == nil {
		r.shape = make([]float32, len(fields[0]))
	}
	for i := range r.shape {
		r.shape[i] = fields[0][i]*float32(1-pose.blend) + fields[1][i]*float32(pose.blend)
	}

	scale := float64(min(dotCols, dotRows)) / 2 / splashFit
	cx, cy := float64(dotCols)/2, float64(dotRows)/2
	sy, cyaw := math.Sincos(pose.turn)
	sx, cpitch := math.Sincos(pose.tilt)

	project := func(p, n [3]float64) {
		x1 := p[0]*cyaw + p[2]*sy
		z1 := -p[0]*sy + p[2]*cyaw
		y2 := p[1]*cpitch - z1*sx
		z2 := p[1]*sx + z1*cpitch
		persp := 4.4 / (4.4 - z2)
		col := int(math.Floor(cx + x1*scale*persp))
		row := int(math.Floor(cy + y2*scale*persp))
		if col < 0 || col >= dotCols || row < 0 || row >= dotRows {
			return
		}
		i := row*dotCols + col
		if float32(z2) <= r.depth[i] {
			return
		}
		r.depth[i] = float32(z2)
		nx1 := n[0]*cyaw + n[2]*sy
		nz1 := -n[0]*sy + n[2]*cyaw
		ny2 := n[1]*cpitch - nz1*sx
		nz2 := n[1]*sx + nz1*cpitch
		r.color[i] = light.shade([3]float64{nx1, ny2, nz2}, (p[0]+p[1]+2)/4)
	}

	g := splashGrid
	for row := 1; row < g-1; row++ {
		for col := 1; col < g-1; col++ {
			i := row*g + col
			d := float64(r.shape[i])
			if d < -splashStep {
				continue
			}
			x := float64(col)*splashStep - splashExtent
			y := float64(row)*splashStep - splashExtent
			dx := float64(r.shape[i+1] - r.shape[i-1])
			dy := float64(r.shape[i+g] - r.shape[i-g])
			length := math.Hypot(dx, dy)
			if length == 0 {
				length = 1
			}
			gx, gy := dx/length, dy/length
			if d > 0 {
				edge := min(max(1-d/splashBevel, 0), 1)
				nz := math.Sqrt(1 - edge*edge)
				z := splashHalfDepth - splashBevel + splashBevel*nz
				project([3]float64{x, y, z}, [3]float64{-gx * edge, -gy * edge, nz})
				project([3]float64{x, y, -z}, [3]float64{-gx * edge, -gy * edge, -nz})
			}
			if math.Abs(d) < splashStep*0.8 {
				side := splashHalfDepth - splashBevel
				layers := int(math.Ceil(side * 2 / splashStep))
				for layer := 0; layer <= layers; layer++ {
					z := -side + float64(layer)/float64(layers)*side*2
					project([3]float64{x - gx*d, y - gy*d, z}, [3]float64{-gx, -gy, 0})
				}
			}
		}
	}

	if len(r.cells) < cols*rows {
		r.cells = make([]splashCell, cols*rows)
	}
	cells := r.cells[:cols*rows]
	for row := range rows {
		for col := range cols {
			var c splashCell
			var sum splashRGB
			count := 0
			for k, bit := range splashDotBits {
				i := (row*4+k/2)*dotCols + col*2 + k%2
				if math.IsInf(float64(r.depth[i]), -1) {
					continue
				}
				c.dots |= bit
				for ch := range sum {
					sum[ch] += r.color[i][ch]
				}
				count++
			}
			if count > 0 {
				for ch := range sum {
					c.rgb[ch] = uint8(math.Round(sum[ch] / float64(count)))
				}
			}
			cells[row*cols+col] = c
		}
	}
	return cells
}
