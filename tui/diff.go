package tui

import (
	"encoding/json"
	"fmt"
	"image/color"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v3"
	"github.com/alecthomas/chroma/v3/lexers"
	"github.com/alecthomas/chroma/v3/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/pmezard/go-difflib/difflib"

	"github.com/parallelworks/piko/serverapi"
)

const (
	// A new file is capped lower because every line of it is new, where an edit's
	// cap covers only the changed hunks and their context.
	maxEditDiffLines  = 100
	maxWriteDiffLines = 50
	resultIndent      = "    "
	diffContext       = 3
)

func editDiffTool(name string) bool { return name == "EditFile" || name == "WriteFile" }

type editToolArgs struct {
	Path      string `json:"path"`
	OldString string `json:"old_string"`
	NewString string `json:"new_string"`
	// A pointer separates a missing argument from a deliberate empty file.
	Content    *string `json:"content"`
	ReplaceAll bool    `json:"replace_all"`
}

func parseEditArgs(argsJSON string) (editToolArgs, bool) {
	var a editToolArgs
	if json.Unmarshal([]byte(argsJSON), &a) != nil {
		return editToolArgs{}, false
	}
	return a, true
}

// renderEditDiff renders the diff shown under a tool block. EditFile produces a +/- diff
// (line-numbered when startLine > 0); WriteFile shows the new file's contents numbered 1..N
// with no +/- marker or background. startLine is ignored for WriteFile.
func renderEditDiff(toolName, argsJSON string, width, startLine int) string {
	b := &diffBuilder{pal: activeDiffTheme(), indent: resultIndent, limit: max(width-len(resultIndent), 8)}

	a, ok := parseEditArgs(argsJSON)
	if !ok {
		return ""
	}

	switch toolName {
	case "EditFile":
		b.maxLines = maxEditDiffLines
		// The lexer describes the file as it will be, so the removed side gets no
		// token data and falls back to codeFg.
		b.lineDiff(startLine, splitLines(a.OldString), splitLines(a.NewString),
			highlightLines(a.NewString, a.Path))
	case "WriteFile":
		var written string
		if a.Content != nil {
			written = *a.Content
		}
		// Cap the input, not just the output, so the lexer never sees the whole file.
		content, dropped := capDiffLines(written, maxWriteDiffLines)
		// Long lines wrap, so the rows need the cap as well as the input.
		b.maxLines, b.more = maxWriteDiffLines, dropped
		lines := splitLines(content)
		b.gutterW = len(strconv.Itoa(max(len(lines), 1)))
		hl := highlightLines(content, a.Path)
		for k, l := range lines {
			b.numberedLine(k+1, l, lineFg(hl, k, l))
		}
	default:
		return ""
	}
	return b.String()
}

// plainText is the no-op emphasis, for callers that style the whole row.
func plainText(s string) string { return s }

func boldText(s string) string { return boldStyle.Render(s) }

// editSummary is the one-line outcome under an edit tool's header, counting the
// whole edit rather than the capped diff below it. Rows that are dimmed as a
// whole pass plainText for emph: a styled run inside a styled string lets the
// outer color back in after it.
func editSummary(toolName, argsJSON string, emph func(string) string) string {
	count := func(n int) string { return emph(strconv.Itoa(n)) + " " + pluralNoun(n, "line") }

	a, ok := parseEditArgs(argsJSON)
	if !ok {
		return ""
	}

	switch toolName {
	case "EditFile":
		added, removed := lineDelta(splitLines(a.OldString), splitLines(a.NewString))
		switch {
		case added > 0 && removed > 0:
			return "Added " + count(added) + ", removed " + count(removed)
		case added > 0:
			return "Added " + count(added)
		case removed > 0:
			return "Removed " + count(removed)
		}
		return ""
	case "WriteFile":
		if a.Content == nil {
			return ""
		}
		s := "Wrote " + count(len(splitLines(*a.Content)))
		if a.Path != "" {
			s += " to " + emph(sanitizeLabel(a.Path))
		}
		return s
	}
	return ""
}

// GetOpCodes, not GetGroupedOpCodes: the grouped form windows to the context
// radius and would undercount an edit spanning several hunks.
func lineDelta(oldLines, newLines []string) (added, removed int) {
	for _, op := range difflib.NewMatcher(oldLines, newLines).GetOpCodes() {
		switch op.Tag {
		case 'd':
			removed += op.I2 - op.I1
		case 'i':
			added += op.J2 - op.J1
		case 'r':
			removed += op.I2 - op.I1
			added += op.J2 - op.J1
		}
	}
	return added, removed
}

type diffBuilder struct {
	pal      diffTheme
	indent   string
	limit    int
	maxLines int
	lines    []string
	// gutterW is the width of the line-number column; 0 means no gutter.
	gutterW int
	// Set when a path early-stops so String() can report the dropped line count.
	more int
}

func (b *diffBuilder) String() string {
	if len(b.lines) == 0 {
		return ""
	}
	more := b.more
	if b.maxLines > 0 && len(b.lines) > b.maxLines {
		more += len(b.lines) - b.maxLines
		b.lines = b.lines[:b.maxLines]
	}
	out := strings.Join(b.lines, "\n")
	if more > 0 {
		out += "\n" + moreLinesNote(b.indent, more, "")
	}
	return out
}

func (b *diffBuilder) add(rendered string) { b.lines = append(b.lines, b.indent+rendered) }

// gutter renders the right-aligned line number plus a two-space separator in the given
// style, or "" when unnumbered. Changed lines pass the diff-block style so the number sits
// on the same red/green background; context and new-file lines pass a dim, background-less style.
func (b *diffBuilder) gutter(num int, style lipgloss.Style) string {
	if b.gutterW == 0 {
		return ""
	}
	return style.Render(fmt.Sprintf("%*d  ", b.gutterW, num))
}

// blankGutter is the gutter of a wrapped line's later rows, so its number shows once.
func (b *diffBuilder) blankGutter(style lipgloss.Style) string {
	if b.gutterW == 0 {
		return ""
	}
	return style.Render(strings.Repeat(" ", b.gutterW+2))
}

// dimGutter is the background-less gutter style for context and new-file lines.
func (b *diffBuilder) dimGutter() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(b.pal.ctxFg)
}

// codeLimit is the width available for line content after the gutter.
func (b *diffBuilder) codeLimit() int {
	if b.gutterW == 0 {
		return b.limit
	}
	return max(b.limit-b.gutterW-2, 8)
}

func (b *diffBuilder) lineDiff(startLine int, oldLines, newLines []string, newHL [][]string) {
	if startLine > 0 {
		b.gutterW = len(strconv.Itoa(startLine + max(len(oldLines), len(newLines)) - 1))
	}
	groups := difflib.NewMatcher(oldLines, newLines).GetGroupedOpCodes(diffContext)
	for gi, group := range groups {
		if gi > 0 {
			b.separator()
		}
		b.hunk(startLine, startLine, group, oldLines, newLines, newHL)
	}
}

func (b *diffBuilder) separator() {
	b.add(lipgloss.NewStyle().Foreground(b.pal.sepFg).Render("⋮"))
}

// hunk draws ops, numbering removed lines from oldStart and the rest from newStart.
func (b *diffBuilder) hunk(oldStart, newStart int, ops []difflib.OpCode, oldLines, newLines []string, newHL [][]string) {
	for _, op := range ops {
		switch op.Tag {
		case 'e':
			for k := 0; k < op.I2-op.I1; k++ {
				i, j := op.I1+k, op.J1+k
				b.ctxLine(newStart+j, oldLines[i], lineFg(newHL, j, oldLines[i]))
			}
		case 'd':
			for i := op.I1; i < op.I2; i++ {
				b.codeLine(oldStart+i, "- ", oldLines[i], nil, nil, b.pal.del)
			}
		case 'i':
			for j := op.J1; j < op.J2; j++ {
				b.codeLine(newStart+j, "+ ", newLines[j], nil, lineFg(newHL, j, newLines[j]), b.pal.add)
			}
		case 'r':
			b.replace(oldStart, newStart, op, oldLines, newLines, newHL)
		}
	}
}

// Word-level emphasis needs equal line counts to pair rows; unequal hunks fall back to whole-line blocks.
func (b *diffBuilder) replace(oldStart, newStart int, op difflib.OpCode, oldLines, newLines []string, newHL [][]string) {
	n := op.I2 - op.I1
	if n != op.J2-op.J1 {
		for i := op.I1; i < op.I2; i++ {
			b.codeLine(oldStart+i, "- ", oldLines[i], nil, nil, b.pal.del)
		}
		for j := op.J1; j < op.J2; j++ {
			b.codeLine(newStart+j, "+ ", newLines[j], nil, lineFg(newHL, j, newLines[j]), b.pal.add)
		}
		return
	}
	delMask := make([][]bool, n)
	addMask := make([][]bool, n)
	for k := range n {
		o, a := wordSegments(oldLines[op.I1+k], newLines[op.J1+k])
		delMask[k], addMask[k] = o.runeMask(), a.runeMask()
	}
	for k := range n {
		i := op.I1 + k
		b.codeLine(oldStart+i, "- ", oldLines[i], delMask[k], nil, b.pal.del)
	}
	for k := range n {
		j := op.J1 + k
		b.codeLine(newStart+j, "+ ", newLines[j], addMask[k], lineFg(newHL, j, newLines[j]), b.pal.add)
	}
}

// ctxLine renders an unchanged context line. The two-space indent stands in for the
// +/- marker so context aligns with the changed lines around it.
func (b *diffBuilder) ctxLine(num int, line string, fg []string) {
	gutter := b.gutter(num, b.dimGutter())
	for _, row := range wrapStyled(line, max(b.codeLimit()-2, 1), fg, nil, fallbackStyle(b.pal.ctxFg)) {
		b.add(gutter + "  " + row)
		gutter = b.blankGutter(b.dimGutter())
	}
}

// codeLine renders one +/- changed line as a full-width background block, with syntax
// foreground (fg, per-rune hex; "" falls back to codeFg) and side.wordBg on the runes in
// mask. The marker and gutter take side.markFg so the +/- does not read as code.
func (b *diffBuilder) codeLine(num int, prefix, line string, mask []bool, fg []string, side diffSide) {
	limit := b.codeLimit()
	markStyle := lipgloss.NewStyle().Background(side.bg).Foreground(side.markFg)
	style := func(hex string, changed bool) lipgloss.Style {
		s := lipgloss.NewStyle().Background(side.bg).Foreground(b.pal.codeFg)
		if changed {
			s = s.Background(side.wordBg)
		}
		if hex != "" {
			if changed {
				hex = liftHex(hex, b.pal.lift)
			}
			s = s.Foreground(lipgloss.Color(hex))
		}
		return s
	}
	// The gutter shares the block's background so a changed line reads as one continuous mark.
	gutter, mark := b.gutter(num, markStyle), prefix
	for _, row := range wrapStyled(line, max(limit-len(prefix), 1), fg, mask, style) {
		block := markStyle.Render(mark) + row
		if w := ansi.StringWidth(block); w < limit {
			block += lipgloss.NewStyle().Background(side.bg).Render(strings.Repeat(" ", limit-w))
		}
		b.add(gutter + block)
		gutter, mark = b.blankGutter(markStyle), strings.Repeat(" ", len(prefix))
	}
}

// fallbackStyle is the styledRuns callback for rows with no diff background. A path chroma
// cannot lex colors no runes at all, so fb keeps those rows off the terminal's default fg.
func fallbackStyle(fb color.Color) func(hex string, changed bool) lipgloss.Style {
	return func(hex string, _ bool) lipgloss.Style {
		if hex == "" {
			return lipgloss.NewStyle().Foreground(fb)
		}
		return lipgloss.NewStyle().Foreground(lipgloss.Color(hex))
	}
}

// wrapStyled cuts line into rows of at most width cells and styles each, its runs offset into fg and mask so every rune keeps its color.
func wrapStyled(line string, width int, fg []string, mask []bool, style func(hex string, changed bool) lipgloss.Style) []string {
	var rows []string
	for piece := range strings.SplitSeq(ansi.Hardwrap(line, width, true), "\n") {
		rows = append(rows, styledRuns(piece, fg, mask, style))
		n := utf8.RuneCountInString(piece)
		fg, mask = fg[min(n, len(fg)):], mask[min(n, len(mask)):]
	}
	return rows
}

// numberedLine renders a WriteFile content line: gutter + syntax-highlighted code, no marker,
// no background.
func (b *diffBuilder) numberedLine(num int, line string, fg []string) {
	gutter := b.gutter(num, b.dimGutter())
	for _, row := range wrapStyled(line, b.codeLimit(), fg, nil, fallbackStyle(b.pal.codeFg)) {
		b.add(gutter + row)
		gutter = b.blankGutter(b.dimGutter())
	}
}

// styledRuns renders line rune-by-rune, coalescing runs that share the same (fg hex, changed)
// pair and styling each via style().
func styledRuns(line string, fg []string, mask []bool, style func(hex string, changed bool) lipgloss.Style) string {
	runes := []rune(line)
	var sb strings.Builder
	for i := 0; i < len(runes); {
		hex, changed := runeStyle(fg, mask, i)
		j := i + 1
		for j < len(runes) {
			if h, c := runeStyle(fg, mask, j); h != hex || c != changed {
				break
			}
			j++
		}
		sb.WriteString(style(hex, changed).Render(string(runes[i:j])))
		i = j
	}
	return sb.String()
}

func runeStyle(fg []string, mask []bool, i int) (hex string, changed bool) {
	if i < len(fg) {
		hex = fg[i]
	}
	if i < len(mask) {
		changed = mask[i]
	}
	return hex, changed
}

// moreLinesNote is the dim "… +N more lines" footer shared by the diff cap, the
// queued messages and the transcript's collapsed blocks, which add " (ctrl+o)".
func moreLinesNote(indent string, more int, hint string) string {
	return indent + dimStyle.Render(fmt.Sprintf("… +%d more lines%s", more, hint))
}

// wseg pairs tokens with a parallel changed flag (index-aligned).
type wseg struct {
	toks    []string
	changed []bool
}

func (s *wseg) push(toks []string, changed bool) {
	for _, t := range toks {
		s.toks = append(s.toks, t)
		s.changed = append(s.changed, changed)
	}
}

// runeMask expands the per-token flags to a per-rune mask aligned with the line's runes.
func (s wseg) runeMask() []bool {
	var m []bool
	for i, t := range s.toks {
		for range t {
			m = append(m, s.changed[i])
		}
	}
	return m
}

func wordSegments(oldLine, newLine string) (wseg, wseg) {
	a, c := splitTokens(oldLine), splitTokens(newLine)
	var o, n wseg
	for _, op := range difflib.NewMatcher(a, c).GetOpCodes() {
		switch op.Tag {
		case 'e':
			o.push(a[op.I1:op.I2], false)
			n.push(c[op.J1:op.J2], false)
		case 'd':
			o.push(a[op.I1:op.I2], true)
		case 'i':
			n.push(c[op.J1:op.J2], true)
		case 'r':
			o.push(a[op.I1:op.I2], true)
			n.push(c[op.J1:op.J2], true)
		}
	}
	return o, n
}

// Splitting into word/non-word runs makes word-level diffs highlight whole identifiers, not single characters.
func splitTokens(s string) []string {
	var toks []string
	var cur strings.Builder
	curWord := false
	for _, r := range s {
		w := isWordRune(r)
		if cur.Len() > 0 && w != curWord {
			toks = append(toks, cur.String())
			cur.Reset()
		}
		curWord = w
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		toks = append(toks, cur.String())
	}
	return toks
}

var lexerFor = map[string]chroma.Lexer{}

// matchLexer caches lexers.Match, which reads only the file name and tries every lexer's globs, milliseconds a call.
func matchLexer(path string) chroma.Lexer {
	name := filepath.Base(path)
	lexer, ok := lexerFor[name]
	if !ok {
		lexer = lexers.Match(name)
		lexerFor[name] = lexer
	}
	return lexer
}

// highlightLines returns per-line, per-rune foreground hex aligned with splitLines(src),
// or nil (callers fall back to plain fg) when no lexer matches or tokenisation desyncs.
func highlightLines(src, path string) [][]string {
	lexer := matchLexer(path)
	if lexer == nil {
		return nil
	}
	style := styles.Get(activeDiffTheme().syntax)

	expanded := strings.ReplaceAll(src, "\t", "    ")
	er := []rune(expanded)
	flat := perRuneHex(chroma.Coalesce(lexer), style, expanded)
	// chroma's EnsureNL may append a trailing newline, so flat can be one longer.
	if len(flat) < len(er) {
		return nil
	}
	flat = flat[:len(er)]

	trimmed := []rune(strings.TrimRight(expanded, "\n"))
	lines := [][]string{}
	cur := []string{}
	for i, r := range trimmed {
		if r == '\n' {
			lines = append(lines, cur)
			cur = []string{}
			continue
		}
		cur = append(cur, flat[i])
	}
	return append(lines, cur)
}

func highlightTokens(lexer chroma.Lexer, src string) (tokens []chroma.Token) {
	// Chroma reports errors during iteration as panics. Discard partial highlighting.
	defer func() {
		if recover() != nil {
			tokens = nil
		}
	}()
	seq, err := lexer.Tokenise(src)
	if err != nil {
		return nil
	}
	return slices.Collect(seq)
}

// perRuneHex returns one foreground hex per rune of src, "" where the token type has no color.
func perRuneHex(lexer chroma.Lexer, style *chroma.Style, src string) []string {
	tokens := highlightTokens(lexer, src)
	if tokens == nil {
		return nil
	}
	out := make([]string, 0, len(src))
	for _, tok := range tokens {
		hex := ""
		if e := style.Get(tok.Type); e.Colour.IsSet() {
			hex = e.Colour.String()
		}
		for range tok.Value {
			out = append(out, hex)
		}
	}
	return out
}

// lineFg returns line k's per-rune fg, or nil when the highlight data is absent or its length
// doesn't match the line (a desync guard).
func lineFg(hl [][]string, k int, line string) []string {
	if hl == nil || k < 0 || k >= len(hl) || len(hl[k]) != len([]rune(line)) {
		return nil
	}
	return hl[k]
}

func capDiffLines(s string, max int) (prefix string, dropped int) {
	if s == "" {
		return s, 0
	}
	from := 0
	for n := 0; n < max && from < len(s); n++ {
		i := strings.IndexByte(s[from:], '\n')
		if i < 0 {
			return s, 0 // fewer than max lines
		}
		from += i + 1
	}
	if from >= len(s) {
		return s, 0
	}
	prefix = strings.TrimRight(s[:from], "\n")
	dropped = strings.Count(s[from:], "\n") + 1
	return prefix, dropped
}

func splitLines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	// lipgloss.Render expands tabs to 4 spaces, but ansi.StringWidth counts a tab
	// as width 0 — expand up front so the block-padding math matches what's drawn.
	s = strings.ReplaceAll(s, "\t", "    ")
	return strings.Split(s, "\n")
}

// renderFileDiff draws a changed file's hunks as an edit's diff is drawn, numbered from the file's own lines.
func renderFileDiff(path string, hunks []serverapi.DiffHunk, width int) string {
	b := &diffBuilder{pal: activeDiffTheme(), limit: max(width, 8)}
	last := 1
	for _, h := range hunks {
		last = max(last, h.OldStart+len(h.Lines), h.NewStart+len(h.Lines))
	}
	b.gutterW = len(strconv.Itoa(last))
	for i, h := range hunks {
		if i > 0 {
			b.separator()
		}
		var oldLines, newLines []string
		for _, line := range h.Lines {
			text := sanitizeLabel(strings.ReplaceAll(line[1:], "\t", "    "))
			switch line[0] {
			case '-':
				oldLines = append(oldLines, text)
			case '+':
				newLines = append(newLines, text)
			default:
				oldLines, newLines = append(oldLines, text), append(newLines, text)
			}
		}
		ops := difflib.NewMatcher(oldLines, newLines).GetOpCodes()
		b.hunk(h.OldStart, h.NewStart, ops, oldLines, newLines, highlightLines(strings.Join(newLines, "\n"), path))
	}
	return b.String()
}
