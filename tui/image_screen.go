package tui

import (
	"image"
	"slices"

	"github.com/charmbracelet/x/ansi"
)

// cellTile is one cell of one row of an image scaled to pixels.
type cellTile struct {
	item     *imageItem
	pixels   image.Point
	row, col int
}

type termCell struct {
	// ink is a glyph or a background: an image drawn over it would hide text.
	ink  bool
	tile cellTile
}

// cellScreen follows the text written to a terminal whose images are cell content: a scroll carries an image, a
// write replaces it, and an image drawn over a cell hides whatever the cell showed.
type cellScreen struct {
	cells          [][]termCell
	width, height  int
	x, y           int
	savedX, savedY int
	top, bottom    int
	pendingWrap    bool
	noWrap         bool
	bg, marked     bool // the pen's background, and any attribute that shows on a blank (reverse, lines)
	reverse        bool
	underline      bool
	strike         bool
	overline       bool
	last           []byte
	lastWidth      int
	state          byte
	parser         *ansi.Parser
}

func newCellScreen() *cellScreen {
	p := ansi.NewParser()
	p.SetDataSize(64)
	return &cellScreen{parser: p}
}

// resize starts a new size with every cell unknown, so nothing is drawn over it until the renderer repaints it.
func (s *cellScreen) resize(width, height int) {
	if width == s.width && height == s.height {
		return
	}
	s.width, s.height = width, height
	s.cells = make([][]termCell, height)
	for y := range s.cells {
		s.cells[y] = slices.Repeat([]termCell{{ink: true}}, width)
	}
	s.x, s.y, s.top, s.bottom, s.pendingWrap = 0, 0, 0, max(0, height-1), false
}

func (s *cellScreen) fill(ink bool) {
	for y := range s.cells {
		for x := range s.cells[y] {
			s.cells[y][x] = termCell{ink: ink}
		}
	}
}

func (s *cellScreen) feed(p []byte) {
	for len(p) > 0 {
		seq, width, n, state := ansi.DecodeSequence(p, s.state, s.parser)
		s.state = state
		if n <= 0 {
			return
		}
		p = p[n:]
		if s.width == 0 || s.height == 0 {
			continue
		}
		switch {
		case width > 0:
			s.print(seq, width)
		case len(seq) == 1:
			s.control(seq[0])
		case len(seq) >= 2 && seq[0] == ansi.ESC:
			switch seq[1] {
			case '[':
				s.csi()
			case ']', 'P', '_', '^', 'X', '\\':
			default:
				if len(seq) == 2 {
					s.esc(seq[1])
				}
			}
		}
	}
}

func (s *cellScreen) print(seq []byte, width int) {
	if width > s.width {
		return
	}
	if s.pendingWrap {
		s.x = 0
		s.linefeed()
	}
	s.pendingWrap = false
	if s.x+width > s.width {
		if s.noWrap {
			s.x = s.width - width
		} else {
			s.x = 0
			s.linefeed()
		}
	}
	ink := s.marked || len(seq) != 1 || seq[0] != ' '
	for i := range width {
		s.cells[s.y][s.x+i] = termCell{ink: ink}
	}
	s.last, s.lastWidth = append(s.last[:0], seq...), width
	if s.x+width >= s.width {
		s.x = s.width - 1
		s.pendingWrap = !s.noWrap
	} else {
		s.x += width
	}
}

func (s *cellScreen) control(b byte) {
	switch b {
	case '\r':
		s.x = 0
	case '\n', '\v', '\f':
		s.linefeed()
	case '\b':
		s.x = max(0, s.x-1)
	case '\t':
		s.x = min(s.width-1, (s.x/8+1)*8)
	default:
		return
	}
	s.pendingWrap = false
}

func (s *cellScreen) esc(final byte) {
	switch final {
	case '7':
		s.savedX, s.savedY = s.x, s.y
	case '8':
		s.x, s.y = s.savedX, s.savedY
	case 'D':
		s.linefeed()
	case 'E':
		s.x = 0
		s.linefeed()
	case 'M':
		if s.y == s.top {
			s.scroll(s.top, s.bottom, -1)
		} else if s.y > 0 {
			s.y--
		}
	case 'c':
		s.fill(false)
		s.x, s.y, s.top, s.bottom = 0, 0, 0, s.height-1
	default:
		return
	}
	s.pendingWrap = false
}

func (s *cellScreen) linefeed() {
	if s.y == s.bottom {
		s.scroll(s.top, s.bottom, 1)
	} else if s.y < s.height-1 {
		s.y++
	}
}

// scroll moves rows top through bottom up by n, or down when n is negative, and blanks the rows it uncovers.
func (s *cellScreen) scroll(top, bottom, n int) {
	if top > bottom {
		return
	}
	region := s.cells[top : bottom+1]
	n = max(-len(region), min(len(region), n))
	if n > 0 {
		copy(region, append(slices.Clone(region[n:]), region[:n]...))
		s.blankRows(bottom-n+1, bottom)
	} else if n < 0 {
		copy(region, append(slices.Clone(region[len(region)+n:]), region[:len(region)+n]...))
		s.blankRows(top, top-n-1)
	}
}

func (s *cellScreen) blankRows(from, to int) {
	for y := max(0, from); y <= min(to, s.height-1); y++ {
		s.erase(y, 0, s.width)
	}
}

func (s *cellScreen) erase(y, from, to int) {
	if y < 0 || y >= s.height {
		return
	}
	for x := max(0, from); x < min(to, s.width); x++ {
		s.cells[y][x] = termCell{ink: s.bg}
	}
}

func (s *cellScreen) csi() {
	cmd := ansi.Cmd(s.parser.Command())
	param := func(i, def int) int {
		v, _ := s.parser.Param(i, def)
		if v <= 0 {
			return def
		}
		return v
	}
	if cmd.Prefix() == '?' && cmd.Intermediate() == 0 && (cmd.Final() == 'h' || cmd.Final() == 'l') {
		s.privateMode(cmd.Final() == 'h')
		return
	}
	if cmd.Prefix() != 0 || cmd.Intermediate() != 0 {
		return
	}
	n := param(0, 1)
	switch cmd.Final() {
	case 'm':
		s.sgr()
		return
	case 'b':
		for range min(n, s.width*s.height) {
			if s.lastWidth > 0 {
				s.print(s.last, s.lastWidth)
			}
		}
		return
	case 'A':
		if s.y >= s.top {
			s.y = max(s.top, s.y-n)
		} else {
			s.y = max(0, s.y-n)
		}
	case 'B', 'e':
		if s.y <= s.bottom {
			s.y = min(s.bottom, s.y+n)
		} else {
			s.y = min(s.height-1, s.y+n)
		}
	case 'C', 'a':
		s.x = min(s.width-1, s.x+n)
	case 'D':
		s.x = max(0, s.x-n)
	case 'E':
		s.y, s.x = min(s.height-1, s.y+n), 0
	case 'F':
		s.y, s.x = max(0, s.y-n), 0
	case 'G', '`':
		s.x = min(s.width-1, n-1)
	case 'd':
		s.y = min(s.height-1, n-1)
	case 'H', 'f':
		s.y, s.x = min(s.height-1, param(0, 1)-1), min(s.width-1, param(1, 1)-1)
	case 'I':
		for range n {
			s.control('\t')
		}
	case 'Z':
		for range n {
			s.x = max(0, (s.x-1)/8*8)
		}
	case 'J':
		s.eraseDisplay(param(0, 0))
	case 'K':
		switch param(0, 0) {
		case 0:
			s.erase(s.y, s.x, s.width)
		case 1:
			s.erase(s.y, 0, s.x+1)
		case 2:
			s.erase(s.y, 0, s.width)
		}
	case 'X':
		s.erase(s.y, s.x, s.x+n)
	case 'P':
		row := s.cells[s.y]
		n = min(n, s.width-s.x)
		copy(row[s.x:], row[s.x+n:])
		s.erase(s.y, s.width-n, s.width)
	case '@':
		row := s.cells[s.y]
		n = min(n, s.width-s.x)
		copy(row[s.x+n:], row[s.x:s.width-n])
		s.erase(s.y, s.x, s.x+n)
	case 'L', 'M':
		if s.y < s.top || s.y > s.bottom {
			return
		}
		if cmd.Final() == 'L' {
			s.scroll(s.y, s.bottom, -n)
		} else {
			s.scroll(s.y, s.bottom, n)
		}
		s.x = 0
	case 'S', 'T':
		// CSI T with several parameters starts mouse highlight tracking, not a scroll.
		if len(s.parser.Params()) > 1 {
			return
		}
		if cmd.Final() == 'S' {
			s.scroll(s.top, s.bottom, n)
		} else {
			s.scroll(s.top, s.bottom, -n)
		}
	case 'r':
		top, bottom := param(0, 1)-1, min(s.height, param(1, s.height))-1
		if top >= bottom {
			return
		}
		s.top, s.bottom, s.x, s.y = top, bottom, 0, 0
	case 's':
		if len(s.parser.Params()) == 0 {
			s.savedX, s.savedY = s.x, s.y
		}
	case 'u':
		s.x, s.y = s.savedX, s.savedY
	default:
		return
	}
	s.pendingWrap = false
}

func (s *cellScreen) eraseDisplay(mode int) {
	switch mode {
	case 0:
		s.erase(s.y, s.x, s.width)
		s.blankRows(s.y+1, s.height-1)
	case 1:
		s.blankRows(0, s.y-1)
		s.erase(s.y, 0, s.x+1)
	case 2, 3:
		s.blankRows(0, s.height-1)
	}
}

func (s *cellScreen) privateMode(set bool) {
	for _, p := range s.parser.Params() {
		switch p.Param(0) {
		case 7:
			s.noWrap = !set
		case 47, 1047, 1049:
			s.fill(!set)
			s.x, s.y, s.top, s.bottom, s.pendingWrap = 0, 0, 0, s.height-1, false
		}
	}
}

func (s *cellScreen) sgr() {
	params := s.parser.Params()
	if len(params) == 0 {
		s.bg, s.reverse, s.underline, s.strike, s.overline = false, false, false, false, false
	}
	for i := 0; i < len(params); i++ {
		code, more := params[i].Param(0), params[i].HasMore()
		switch {
		case code == 0:
			s.bg, s.reverse, s.underline, s.strike, s.overline = false, false, false, false, false
		case code == 4:
			s.underline = !more || params[i+1].Param(0) != 0
		case code == 21:
			s.underline = true
		case code == 24:
			s.underline = false
		case code == 7:
			s.reverse = true
		case code == 27:
			s.reverse = false
		case code == 9:
			s.strike = true
		case code == 29:
			s.strike = false
		case code == 53:
			s.overline = true
		case code == 55:
			s.overline = false
		case code >= 40 && code <= 47, code >= 100 && code <= 107, code == 48:
			s.bg = true
		case code == 49:
			s.bg = false
		}
		switch {
		case more:
			for i+1 < len(params) && params[i].HasMore() {
				i++
			}
		case (code == 38 || code == 48 || code == 58) && i+1 < len(params):
			switch params[i+1].Param(0) {
			case 5:
				i += 2
			case 2:
				i += 4
			}
		}
	}
	s.marked = s.bg || s.reverse || s.underline || s.strike || s.overline
}

// shows reports whether every cell from x for cols cells of row y shows the wanted tiles.
func (s *cellScreen) shows(y, x, cols int, want cellTile) bool {
	for c := range cols {
		want.col = c
		if s.cells[y][x+c].tile != want {
			return false
		}
	}
	return true
}

// inked reports whether any cell from x for cols cells of row y shows text an image would hide.
func (s *cellScreen) inked(y, x, cols int) bool {
	return slices.ContainsFunc(s.cells[y][x:x+cols], func(c termCell) bool { return c.ink })
}

func (s *cellScreen) place(y, x, cols int, tile cellTile) {
	for c := range cols {
		tile.col = c
		s.cells[y][x+c] = termCell{tile: tile}
	}
}
