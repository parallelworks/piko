package tui

import (
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

const (
	sgrReset    = "\x1b[0m"
	reverseOn   = "\x1b[7m"  // current search match / active selection
	underlineOn = "\x1b[4m"  // other (non-current) search matches
	slashCmdOn  = "\x1b[94m" // slash command name, the palette's color 12
)

// highlightRanges flattens a range's own styling to mark it evenly; keepInner keeps it for a caret.
func highlightRanges(styled string, ranges [][2]int, on string, keepInner bool) string {
	if len(ranges) == 0 {
		return styled
	}
	var b strings.Builder
	b.Grow(len(styled) + 16)
	col := 0
	inHi := false
	curSGR := "" // active styling outside the highlight, restored on range exit

	emit := func(seg string, w int) {
		want := colInRanges(col, ranges)
		if want && !inHi {
			enter := ""
			if keepInner {
				enter = curSGR // a caret opened on the range's first cell
			}
			b.WriteString(sgrReset + enter + on)
			inHi = true
		} else if !want && inHi {
			b.WriteString(sgrReset + curSGR)
			inHi = false
		}
		b.WriteString(seg)
		col += w
	}

	for i := 0; i < len(styled); {
		if styled[i] == 0x1b {
			n := escLen(styled[i:])
			seq := styled[i : i+n]
			switch {
			case isSGR(seq):
				if isResetSGR(seq) {
					curSGR = ""
				} else {
					curSGR += seq
				}
				if !inHi {
					b.WriteString(seq)
				} else if keepInner {
					b.WriteString(seq + on)
				}
			default:
				b.WriteString(seq) // OSC 8 hyperlinks and other non-SGR escapes
			}
			i += n
			continue
		}
		r, size := utf8.DecodeRuneInString(styled[i:])
		if r == utf8.RuneError && size <= 1 {
			emit(styled[i:i+1], 1)
			i++
			continue
		}
		emit(styled[i:i+size], max(ansi.StringWidth(string(r)), 0))
		i += size
	}
	if inHi {
		b.WriteString(sgrReset + curSGR)
	}
	return b.String()
}

// paintBackground keeps the line's own colors, unlike highlightRanges, which flattens them.
func paintBackground(styled, bg string, width int) string {
	if pad := width - ansi.StringWidth(styled); pad > 0 {
		styled += strings.Repeat(" ", pad)
	}
	var b strings.Builder
	b.Grow(len(styled) + 32)
	b.WriteString(bg)
	for i := 0; i < len(styled); {
		if styled[i] == 0x1b {
			n := escLen(styled[i:])
			seq := styled[i : i+n]
			b.WriteString(seq)
			// lipgloss writes the short "\x1b[m" reset, which a "\x1b[0m" search misses.
			if isSGR(seq) && isResetSGR(seq) {
				b.WriteString(bg)
			}
			i += n
			continue
		}
		b.WriteByte(styled[i])
		i++
	}
	b.WriteString(sgrReset)
	return b.String()
}

// paintSelection's colOff skips a prompt prefix: 0 for the transcript, inputPromptWidth for input.
func paintSelection(lines []string, a, b cell, colOff int, widthAt func(row int) int) {
	a, b = orderCells(a, b)
	for row := max(a.row, 0); row <= b.row && row < len(lines); row++ {
		start, end := colOff, widthAt(row)
		if row == a.row {
			start = a.col + colOff
		}
		if row == b.row {
			end = min(b.col+colOff, widthAt(row))
		}
		if end > start {
			lines[row] = highlightRanges(lines[row], [][2]int{{start, end}}, reverseOn, false)
		}
	}
}

func isSGR(seq string) bool {
	return len(seq) >= 3 && seq[0] == 0x1b && seq[1] == '[' && seq[len(seq)-1] == 'm'
}

func isResetSGR(seq string) bool {
	return seq == "\x1b[0m" || seq == "\x1b[m"
}

func colInRanges(col int, ranges [][2]int) bool {
	for _, r := range ranges {
		if col >= r[0] && col < r[1] {
			return true
		}
	}
	return false
}

// escLen is the byte length of the escape sequence at the start of s, which must begin with ESC.
func escLen(s string) int {
	if len(s) < 2 {
		return len(s)
	}
	switch s[1] {
	case '[':
		j := 2
		for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
			j++
		}
		if j < len(s) {
			j++
		}
		return j
	case ']', 'P', 'X', '^', '_':
		// OSC / DCS / SOS / PM / APC — a string escape terminated by BEL or ST.
		j := 2
		for j < len(s) {
			if s[j] == 0x07 {
				return j + 1
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2
			}
			j++
		}
		return j
	default:
		return 2
	}
}

// matchRanges needs ANSI-free plain text and an already-lowercased query.
func matchRanges(plain, lowerQuery string) [][2]int {
	if lowerQuery == "" {
		return nil
	}
	lower := strings.ToLower(plain)
	var out [][2]int
	from := 0
	for {
		idx := strings.Index(lower[from:], lowerQuery)
		if idx < 0 {
			break
		}
		bs := from + idx
		be := bs + len(lowerQuery)
		// ToLower can change a rune's byte length, so bs/be index only into lower.
		cs := ansi.StringWidth(lower[:bs])
		ce := cs + ansi.StringWidth(lower[bs:be])
		out = append(out, [2]int{cs, ce})
		from = be
	}
	return out
}

// plain must be ANSI-free; trailing dots are punctuation, not part of the name.
func slashTokenRanges(plain string, known func(string) bool) [][2]int {
	var out [][2]int
	for _, loc := range slashCommandPattern.FindAllStringIndex(plain, -1) {
		match := plain[loc[0]:loc[1]]
		if strings.HasSuffix(match, "/") {
			continue
		}
		bs := loc[0] + strings.Index(match, "/")
		be := len(strings.TrimRight(plain[:loc[1]], "."))
		if !known(plain[bs+1 : be]) {
			continue
		}
		cs := ansi.StringWidth(plain[:bs])
		out = append(out, [2]int{cs, cs + ansi.StringWidth(plain[bs:be])})
	}
	return out
}
