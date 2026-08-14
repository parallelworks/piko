package tui

import (
	"strings"
	"unicode/utf8"
)

// maxInlineMath bounds how far a lone $ may reach for its partner, so a stray
// dollar sign cannot swallow the rest of a line.
const maxInlineMath = 200

var mathAtoms = map[string]string{
	"times": "×", "cdot": "·", "div": "÷", "pm": "±", "mp": "∓",
	"le": "≤", "leq": "≤", "ge": "≥", "geq": "≥", "ne": "≠", "neq": "≠",
	"approx": "≈", "equiv": "≡", "sim": "∼", "propto": "∝", "infty": "∞",
	"in": "∈", "notin": "∉", "subset": "⊂", "subseteq": "⊆", "cup": "∪", "cap": "∩",
	"forall": "∀", "exists": "∃", "emptyset": "∅", "angle": "∠", "degree": "°",
	"ldots": "…", "dots": "…", "cdots": "⋯", "prime": "′", "star": "⋆", "circ": "∘",
	"lt": "<", "gt": ">", "leftbrace": "{", "rightbrace": "}",

	"rightarrow": "→", "to": "→", "leftarrow": "←", "gets": "←",
	"leftrightarrow": "↔", "Rightarrow": "⇒", "Leftarrow": "⇐", "Leftrightarrow": "⇔",
	"mapsto": "↦", "uparrow": "↑", "downarrow": "↓",

	"sum": "∑", "prod": "∏", "int": "∫", "oint": "∮",
	"partial": "∂", "nabla": "∇", "lim": "lim", "log": "log", "ln": "ln",
	"sin": "sin", "cos": "cos", "tan": "tan", "exp": "exp", "min": "min", "max": "max",

	"alpha": "α", "beta": "β", "gamma": "γ", "delta": "δ", "epsilon": "ε",
	"varepsilon": "ε", "zeta": "ζ", "eta": "η", "theta": "θ", "vartheta": "ϑ",
	"iota": "ι", "kappa": "κ", "lambda": "λ", "mu": "μ", "nu": "ν", "xi": "ξ",
	"pi": "π", "rho": "ρ", "sigma": "σ", "tau": "τ", "upsilon": "υ", "phi": "φ",
	"varphi": "φ", "chi": "χ", "psi": "ψ", "omega": "ω",
	"Gamma": "Γ", "Delta": "Δ", "Theta": "Θ", "Lambda": "Λ", "Xi": "Ξ", "Pi": "Π",
	"Sigma": "Σ", "Upsilon": "Υ", "Phi": "Φ", "Psi": "Ψ", "Omega": "Ω",

	// Layout directives and spacing macros carry no meaning in plain text.
	"left": "", "right": "", "displaystyle": "", "textstyle": "", "limits": "",
	"nolimits": "", "bigl": "", "bigr": "", "Bigl": "", "Bigr": "", "!": "",
	"nonumber": "", "notag": "",
	",": " ", ";": " ", ":": " ", " ": " ", "quad": " ", "qquad": "  ", "\\": " ",
}

// mathUnwrap are commands whose sole brace group is plain text to be kept as-is.
var mathUnwrap = map[string]bool{
	"text": true, "textrm": true, "textbf": true, "textit": true,
	"mathrm": true, "mathbf": true, "mathit": true, "mathsf": true,
	"mathtt": true, "mathbb": true, "mathcal": true, "operatorname": true,
}

// mathDrop are commands whose brace group names a structure rather than
// content. An unknown command keeps its argument, so without this
// \begin{aligned} would render as the word "beginaligned".
var mathDrop = map[string]bool{
	"begin": true, "end": true, "label": true, "ref": true, "eqref": true,
	"tag": true, "hspace": true, "vspace": true,
}

var sqrtRoots = map[string]string{"3": "∛", "4": "∜"}

var superscripts = map[rune]rune{
	'0': '⁰', '1': '¹', '2': '²', '3': '³', '4': '⁴', '5': '⁵', '6': '⁶', '7': '⁷',
	'8': '⁸', '9': '⁹', '+': '⁺', '-': '⁻', '=': '⁼', '(': '⁽', ')': '⁾',
	'a': 'ᵃ', 'b': 'ᵇ', 'c': 'ᶜ', 'd': 'ᵈ', 'e': 'ᵉ', 'f': 'ᶠ', 'g': 'ᵍ', 'h': 'ʰ',
	'i': 'ⁱ', 'j': 'ʲ', 'k': 'ᵏ', 'l': 'ˡ', 'm': 'ᵐ', 'n': 'ⁿ', 'o': 'ᵒ', 'p': 'ᵖ',
	'r': 'ʳ', 's': 'ˢ', 't': 'ᵗ', 'u': 'ᵘ', 'v': 'ᵛ', 'w': 'ʷ', 'x': 'ˣ', 'y': 'ʸ',
	'z': 'ᶻ',
}

var subscripts = map[rune]rune{
	'0': '₀', '1': '₁', '2': '₂', '3': '₃', '4': '₄', '5': '₅', '6': '₆', '7': '₇',
	'8': '₈', '9': '₉', '+': '₊', '-': '₋', '=': '₌', '(': '₍', ')': '₎',
	'a': 'ₐ', 'e': 'ₑ', 'h': 'ₕ', 'i': 'ᵢ', 'j': 'ⱼ', 'k': 'ₖ', 'l': 'ₗ', 'm': 'ₘ',
	'n': 'ₙ', 'o': 'ₒ', 'p': 'ₚ', 'r': 'ᵣ', 's': 'ₛ', 't': 'ₜ', 'u': 'ᵤ', 'v': 'ᵥ',
	'x': 'ₓ',
}

// unicodeMath rewrites LaTeX math in prose to readable Unicode. Models that
// favor LaTeX emit it inline in ordinary sentences, and glamour renders none of
// it. Anything that fails a check is left byte-for-byte alone.
func unicodeMath(content string) string {
	if !strings.Contains(content, "$") && !strings.Contains(content, `\`) {
		return content
	}
	closer := ""
	return mapFencedLines(content, func(line string, inFence bool) string {
		if inFence {
			return line
		}
		trimmed := strings.TrimSpace(line)
		if closer != "" {
			body, closed := strings.CutSuffix(trimmed, closer)
			if !closed {
				return displayMath(trimmed)
			}
			closer = ""
			return displayTail(body)
		}
		if inner, ok := wholeLineDisplay(trimmed); ok {
			return "\n" + displayMath(inner) + "\n"
		}
		if body, close, ok := opensDisplay(trimmed); ok {
			closer = close
			return displayHead(body)
		}
		return mathLine(line)
	})
}

// displayMath renders a display equation as a blockquote: goldmark strips a
// leading indent from a paragraph line, so a quote is the only way to set the
// equation apart without a new style config.
func displayMath(src string) string {
	return "> " + mathText(src)
}

// displayHead and displayTail emit the content sharing a line with an opening
// or closing delimiter. The blank line each adds keeps the quote a block of its
// own: a plain paragraph line touching a blockquote is a lazy continuation and
// would be swallowed into it.
func displayHead(body string) string {
	if body == "" {
		return ""
	}
	return "\n" + displayMath(body)
}

func displayTail(body string) string {
	if body == "" {
		return ""
	}
	return displayMath(body) + "\n"
}

// mathText converts one math span to terminal-ready markdown. Spacing macros
// sit next to literal spaces in the source, so runs are collapsed rather than
// rendering "a   b".
func mathText(src string) string {
	return escapeMarkdown(strings.Join(strings.Fields(convertMath(src)), " "))
}

var displayDelims = []struct{ open, close string }{{"$$", "$$"}, {`\[`, `\]`}}

// opensDisplay reports a line that opens a display equation whose closing
// delimiter lands on a later line. Models routinely open on one line and close
// several lines later, and just as routinely leave content on the delimiter
// line, so the opener is matched by prefix rather than requiring a lone marker.
func opensDisplay(trimmed string) (string, string, bool) {
	for _, d := range displayDelims {
		if body, ok := strings.CutPrefix(trimmed, d.open); ok && !strings.Contains(body, d.close) {
			return body, d.close, true
		}
	}
	return "", "", false
}

func wholeLineDisplay(trimmed string) (string, bool) {
	for _, d := range displayDelims {
		if len(trimmed) > len(d.open)+len(d.close) &&
			strings.HasPrefix(trimmed, d.open) && strings.HasSuffix(trimmed, d.close) {
			inner := trimmed[len(d.open) : len(trimmed)-len(d.close)]
			if !strings.Contains(inner, d.close) {
				return inner, true
			}
		}
	}
	return "", false
}

// mathLine converts every math span in one prose line, leaving inline code
// spans verbatim.
func mathLine(line string) string {
	var b strings.Builder
	for i := 0; i < len(line); {
		switch {
		case line[i] == '`':
			i = copyCodeSpan(&b, line, i)
		case strings.HasPrefix(line[i:], "$$"):
			if inner, next, ok := scanPaired(line, i, "$$", "$$"); ok {
				b.WriteString(mathText(inner))
				i = next
				continue
			}
			b.WriteString("$$")
			i += 2
		case strings.HasPrefix(line[i:], `\(`):
			if inner, next, ok := scanPaired(line, i, `\(`, `\)`); ok && mathish(inner) {
				b.WriteString(mathText(inner))
				i = next
				continue
			}
			b.WriteString(`\(`)
			i += 2
		case strings.HasPrefix(line[i:], `\[`):
			if inner, next, ok := scanPaired(line, i, `\[`, `\]`); ok && mathish(inner) {
				b.WriteString(mathText(inner))
				i = next
				continue
			}
			b.WriteString(`\[`)
			i += 2
		case line[i] == '$':
			if inner, next, ok := scanInlineDollar(line, i); ok {
				b.WriteString(mathText(inner))
				i = next
				continue
			}
			b.WriteByte('$')
			i++
		default:
			b.WriteByte(line[i])
			i++
		}
	}
	return b.String()
}

func scanPaired(line string, start int, open, close string) (string, int, bool) {
	rest := line[start+len(open):]
	end := strings.Index(rest, close)
	if end <= 0 {
		return "", 0, false
	}
	return rest[:end], start + len(open) + end + len(close), true
}

// mathish reports whether a span carries a LaTeX or operator signal. Models
// also write \( and \[ to escape a literal bracket in prose, so a span of
// plain words such as \[INFO\] is left alone rather than read as an equation.
func mathish(s string) bool {
	return strings.ContainsAny(s, `\^_{}+=<>/*`)
}

// mathTrailers cannot end an expression but routinely end a shell fragment:
// "$HOME/bin:$PATH" and "tasks=$SLURM_NTASKS" would otherwise read as math and
// lose both dollar signs.
const mathTrailers = ":=/"

// scanInlineDollar decides whether $...$ is math or two ordinary dollar signs.
// Prose is full of prices and shell variables, so every check below rejects a
// real-world false positive: "$5 and $10", "$100-$200", "$(date)", "$HOME".
func scanInlineDollar(line string, start int) (string, int, bool) {
	if start+1 >= len(line) || line[start+1] == '(' {
		return "", 0, false
	}
	end := strings.IndexByte(line[start+1:], '$')
	if end < 0 {
		return "", 0, false
	}
	close := start + 1 + end
	inner := line[start+1 : close]
	if inner == "" || len(inner) > maxInlineMath || strings.TrimSpace(inner) != inner {
		return "", 0, false
	}
	if strings.IndexByte(mathTrailers, inner[len(inner)-1]) >= 0 {
		return "", 0, false
	}
	if close+1 < len(line) && isDigit(line[close+1]) {
		return "", 0, false
	}
	if strings.ContainsAny(inner, " \t") && !strings.ContainsAny(inner, `\^_{=`) {
		return "", 0, false
	}
	return inner, close + 1, true
}

func convertMath(src string) string {
	var b strings.Builder
	for i := 0; i < len(src); {
		switch c := src[i]; c {
		case '\\':
			i = writeCommand(&b, src, i)
		case '^', '_':
			i = writeScripts(&b, src, i)
		case '{', '}':
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

func writeCommand(b *strings.Builder, src string, i int) int {
	name, next := commandName(src, i)
	switch {
	case name == "frac" || name == "dfrac" || name == "tfrac":
		if numSrc, n1, ok := readGroup(src, next); ok {
			if denSrc, n2, ok := readGroup(src, n1); ok {
				num, den := convertMath(numSrc), convertMath(denSrc)
				if num == "" || den == "" {
					b.WriteString(num + den)
					return n2
				}
				b.WriteString(parenthesize(num))
				b.WriteByte('/')
				b.WriteString(denominator(den))
				return n2
			}
		}
	case name == "sqrt":
		root, at := "√", next
		if degree, n, ok := readOptional(src, next); ok {
			at = n
			if r, known := sqrtRoots[degree]; known {
				root = r
			} else if s, ok := toScript(degree, true); ok {
				root = s + root
			}
		}
		if inner, n, ok := readGroup(src, at); ok {
			b.WriteString(root)
			b.WriteString(convertMath(inner))
			return n
		}
	case mathUnwrap[name]:
		if inner, n, ok := readGroup(src, next); ok {
			b.WriteString(convertMath(inner))
			return n
		}
	case mathDrop[name]:
		if _, n, ok := readGroup(src, next); ok {
			return n
		}
	}
	if s, ok := mathAtoms[name]; ok {
		b.WriteString(s)
		return next
	}
	b.WriteString(name)
	return next
}

// writeScripts renders ^ and _ groups. A base carrying both is decided
// together, so a mappable subscript beside an unmappable superscript does not
// render half raised and half parenthesized.
func writeScripts(b *strings.Builder, src string, i int) int {
	body, next, ok := readGroup(src, i+1)
	if !ok || identifierUnderscore(src, i, body, next) {
		b.WriteByte(src[i])
		return i + 1
	}
	markers, bodies := []byte{src[i]}, []string{convertMath(body)}
	if next < len(src) && (src[next] == '^' || src[next] == '_') && src[next] != src[i] {
		if second, n, ok := readGroup(src, next+1); ok {
			markers = append(markers, src[next])
			bodies = append(bodies, convertMath(second))
			next = n
		}
	}
	raised := make([]string, len(bodies))
	for k, text := range bodies {
		s, ok := toScript(text, markers[k] == '^')
		if !ok {
			for j, fallback := range bodies {
				b.WriteByte(markers[j])
				b.WriteByte('(')
				b.WriteString(fallback)
				b.WriteByte(')')
			}
			return next
		}
		raised[k] = s
	}
	b.WriteString(strings.Join(raised, ""))
	return next
}

// identifierUnderscore spots the _ inside a name like SLURM_NTASKS, which a
// model may wrap in math delimiters but never means as a subscript.
func identifierUnderscore(src string, i int, body string, next int) bool {
	return src[i] == '_' && src[i+1] != '{' && len(body) == 1 && isLetter(body[0]) &&
		next < len(src) && (isLetter(src[next]) || isDigit(src[next]))
}

func toScript(s string, sup bool) (string, bool) {
	if s == "" {
		return "", false
	}
	table := subscripts
	if sup {
		table = superscripts
	}
	var b strings.Builder
	for _, r := range s {
		mapped, ok := table[r]
		if !ok {
			return "", false
		}
		b.WriteRune(mapped)
	}
	return b.String(), true
}

// denominator brackets anything past a lone symbol or a plain number, because
// division binds tighter than the implicit multiplication in a denominator:
// a/2σ² would otherwise read as (a/2)·σ².
func denominator(s string) string {
	if utf8.RuneCountInString(s) == 1 || !strings.ContainsFunc(s, func(r rune) bool {
		return (r < '0' || r > '9') && r != ',' && r != '.'
	}) {
		return s
	}
	return "(" + s + ")"
}

// parenthesize wraps a fraction operand only when an operator sits at the top
// level, so N(N+1) stays bare while 1,000,000 × 1,000,001 gets brackets. The
// operators are checked after conversion, so the Unicode forms count too.
func parenthesize(s string) string {
	depth := 0
	for i, r := range s {
		switch r {
		case '(', '[':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
		case ' ', '+', '-', '/', '×', '·', '÷', '±', '∓':
			if depth == 0 && i > 0 {
				return "(" + s + ")"
			}
		}
	}
	return s
}

func commandName(src string, i int) (string, int) {
	j := i + 1
	if j < len(src) && isLetter(src[j]) {
		for j < len(src) && isLetter(src[j]) {
			j++
		}
		return src[i+1 : j], j
	}
	if j < len(src) {
		_, size := utf8.DecodeRuneInString(src[j:])
		return src[j : j+size], j + size
	}
	return "", j
}

// readGroup reads the argument at i: a braced group, a command, or one rune.
func readGroup(src string, i int) (string, int, bool) {
	if i >= len(src) {
		return "", i, false
	}
	switch src[i] {
	case '{':
		depth := 0
		for j := i; j < len(src); j++ {
			switch src[j] {
			case '{':
				depth++
			case '}':
				if depth--; depth == 0 {
					return src[i+1 : j], j + 1, true
				}
			}
		}
		return "", i, false
	case '}', '^', '_':
		return "", i, false
	case '\\':
		_, next := commandName(src, i)
		return src[i:next], next, true
	}
	_, size := utf8.DecodeRuneInString(src[i:])
	return src[i : i+size], i + size, true
}

func readOptional(src string, i int) (string, int, bool) {
	if i >= len(src) || src[i] != '[' {
		return "", i, false
	}
	if end := strings.IndexByte(src[i:], ']'); end > 0 {
		return src[i+1 : i+end], i + end + 1, true
	}
	return "", i, false
}

// markdownSpecials are the characters converted math must not hand back to the
// markdown parser: a pair of subscript underscores or a stray asterisk would
// otherwise be re-parsed as emphasis. < is left to escapeRawHTML, which runs
// after this pass.
const markdownSpecials = "\\`*_[]~"

func escapeMarkdown(s string) string {
	if !strings.ContainsAny(s, markdownSpecials) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		if strings.ContainsRune(markdownSpecials, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
