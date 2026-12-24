// Package textutil holds small text helpers shared by the code agent and its
// subpackages.
package textutil

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// TruncateUTF8 truncates b to at most n bytes, dropping at most one trailing
// rune cut in half by the boundary. Invalid bytes elsewhere in the data were
// there before the cut and are preserved.
func TruncateUTF8(b []byte, n int) []byte {
	if len(b) <= n {
		return b
	}
	b = b[:n]
	for i := 1; i <= utf8.UTFMax && i <= len(b); i++ {
		if !utf8.RuneStart(b[len(b)-i]) {
			continue
		}
		if r, size := utf8.DecodeRune(b[len(b)-i:]); r == utf8.RuneError && size == 1 {
			return b[:len(b)-i]
		}
		return b
	}
	return b
}

// TruncateBytes keeps at most the first limit bytes of value without splitting a UTF-8 character.
func TruncateBytes(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut]
}

// Ellipsize caps s at max bytes without splitting a UTF-8 rune, appending an
// ellipsis when it shortens. The ellipsis comes on top of max, where Clip counts
// runes and fits its "..." within them.
func Ellipsize(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return TruncateBytes(s, max) + "…"
}

// Clip shortens s to at most max runes, ending in "..." when cut, without splitting a multi-byte rune.
func Clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 3 {
		return string(r[:max])
	}
	return string(r[:max-3]) + "..."
}

// FormatDuration renders 42s, 2m 59s or 1h 4m.
func FormatDuration(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

// SanitizeMetadata strips terminal control characters from skill/command
// metadata before it can reach the terminal: C0/C1 controls and DEL are
// dropped (whitespace controls become spaces), so a hostile description can't
// emit ANSI/OSC escapes into the palette or /skills. Bidi and zero-width
// format characters are dropped too — RLO could visually reorder the trust
// labels the display carries.
func SanitizeMetadata(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case r < 0x20 || r == 0x7f || (0x80 <= r && r <= 0x9f):
			return -1
		case (0x202a <= r && r <= 0x202e) || (0x2066 <= r && r <= 0x2069) ||
			(0x200b <= r && r <= 0x200f) || r == 0xfeff:
			return -1
		}
		return r
	}, s)
}

// SanitizeMetadataList runs SanitizeMetadata on each item, changing items in
// place, and returns it.
func SanitizeMetadataList(items []string) []string {
	for i, item := range items {
		items[i] = SanitizeMetadata(item)
	}
	return items
}
