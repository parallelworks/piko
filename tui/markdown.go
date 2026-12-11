package tui

import (
	"os"
	"regexp"
	"strings"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/ansi"
	"charm.land/glamour/v2/styles"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	xansi "github.com/charmbracelet/x/ansi"
)

var (
	mdRenderer            *glamour.TermRenderer
	mdRendererWidth       int
	mdRendererDark        bool
	thinkingRenderer      *glamour.TermRenderer
	thinkingRendererWidth int
	thinkingRendererDark  bool
	// mdDark assumes dark until DetectColorScheme hears otherwise, as lipgloss does.
	mdDark = true
)

// trailingPad strips glamour's per-line padding (individually ANSI-wrapped spaces that bleed into adjacent printed lines).
var trailingPad = regexp.MustCompile(`(?:\x1b\[[0-9;]*m|[ \t])+$`)

// DetectColorScheme reads the terminal's colors for the light/dark theme and the muted text color.
// Call it once, before anything renders: styles built earlier keep the defaults.
func DetectColorScheme() {
	fg, bg := terminalColors(os.Stdin, os.Stdout)
	mdDark = uv.BackgroundColorEvent{Color: bg}.IsDark()
	if profile := colorprofile.Detect(os.Stdout, os.Environ()); profile >= colorprofile.ANSI256 {
		setMutedColor(mutedColor(fg, bg, profile))
	}
}

// bandSGR follows the terminal's background so the band never renders dark-on-dark.
func bandSGR() string {
	if mdDark {
		return "\x1b[48;5;237m"
	}
	return "\x1b[48;5;253m"
}

// markdownStyle strips heading hash markers and the document margin from the built-in glamour theme.
func markdownStyle(dark bool) ansi.StyleConfig {
	cfg := styles.LightStyleConfig
	if dark {
		cfg = styles.DarkStyleConfig
	}
	cfg.H1.Prefix = ""
	cfg.H2.Prefix = ""
	cfg.H3.Prefix = ""
	cfg.H4.Prefix = ""
	cfg.H5.Prefix = ""
	cfg.H6.Prefix = ""
	zero := uint(0)
	cfg.Document.Margin = &zero

	// Inline code: color the word instead of glamour's padded background block,
	// so a `code` span reads as part of its sentence.
	codeColor := "31" // deep sky blue on light backgrounds
	if dark {
		codeColor = "117" // light sky blue on dark backgrounds
	}
	cfg.Code.BackgroundColor = nil
	cfg.Code.Prefix = ""
	cfg.Code.Suffix = ""
	cfg.Code.Color = &codeColor

	// Pinned rather than left at glamour's default so codeBlockGutter, which
	// wrapFencedCode reserves, is guaranteed to match the real indent.
	gutter := uint(codeBlockGutter)
	cfg.CodeBlock.Margin = &gutter

	return cfg
}

func thinkingMarkdownStyle(dark bool) ansi.StyleConfig {
	cfg := markdownStyle(dark)
	var muted *string
	if mutedFg != nil {
		hex := hexColor(mutedFg)
		muted = &hex
	}
	italic := true
	mute := func(p *ansi.StylePrimitive) {
		p.Color = muted
		p.BackgroundColor = nil
	}
	for _, b := range []*ansi.StyleBlock{
		&cfg.Document, &cfg.BlockQuote, &cfg.Paragraph, &cfg.List.StyleBlock, &cfg.Heading,
		&cfg.H1, &cfg.H2, &cfg.H3, &cfg.H4, &cfg.H5, &cfg.H6, &cfg.Code, &cfg.CodeBlock.StyleBlock,
		&cfg.Table.StyleBlock, &cfg.DefinitionList, &cfg.HTMLBlock, &cfg.HTMLSpan,
	} {
		mute(&b.StylePrimitive)
	}
	for _, p := range []*ansi.StylePrimitive{
		&cfg.Text, &cfg.Strikethrough, &cfg.Emph, &cfg.Strong, &cfg.HorizontalRule, &cfg.Item,
		&cfg.Enumeration, &cfg.Task.StylePrimitive, &cfg.Link, &cfg.LinkText, &cfg.Image, &cfg.ImageText,
		&cfg.DefinitionTerm, &cfg.DefinitionDescription,
	} {
		mute(p)
	}
	cfg.Document.Italic = &italic
	cfg.CodeBlock.Theme = ""
	cfg.CodeBlock.Chroma = nil
	return cfg
}

// codeBlockGutter is the left indent glamour gives fenced code blocks.
const codeBlockGutter = 2

func getMarkdownRenderer(width int) *glamour.TermRenderer {
	if mdRenderer != nil && mdRendererWidth == width && mdRendererDark == mdDark {
		return mdRenderer
	}
	mdRenderer = newRenderer(markdownStyle(mdDark), width)
	mdRendererWidth = width
	mdRendererDark = mdDark
	return mdRenderer
}

func getThinkingRenderer(width int) *glamour.TermRenderer {
	if thinkingRenderer != nil && thinkingRendererWidth == width && thinkingRendererDark == mdDark {
		return thinkingRenderer
	}
	thinkingRenderer = newRenderer(thinkingMarkdownStyle(mdDark), width)
	thinkingRendererWidth = width
	thinkingRendererDark = mdDark
	return thinkingRenderer
}

func newRenderer(style ansi.StyleConfig, width int) *glamour.TermRenderer {
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(style),
		glamour.WithWordWrap(width),
		// Models separate lines with single newlines expecting them to show;
		// CommonMark soft breaks would join those lines into one paragraph.
		glamour.WithPreservedNewLines(),
	)
	if err != nil {
		return nil
	}
	return r
}

type markdownCacheKey struct {
	content  string
	width    int
	dark     bool
	thinking bool
}

// Keep widths together so plan and transcript renders do not evict each other.
var (
	mdCache    = map[markdownCacheKey]string{}
	mdCacheCap = 512
)

// RenderMarkdown renders markdown content to styled terminal text, memoized
// per width.
func RenderMarkdown(content string, width int) string {
	key := markdownCacheKey{content: content, width: width, dark: mdDark}
	return renderCached(key, func() string { return renderMarkdownUncached(content, width) })
}

// RenderThinking renders the model's reasoning as muted markdown, memoized
// per width.
func RenderThinking(content string, width int) string {
	key := markdownCacheKey{content: content, width: width, dark: mdDark, thinking: true}
	return renderCached(key, func() string { return renderThinkingUncached(content, width) })
}

func renderCached(key markdownCacheKey, render func() string) string {
	if out, ok := mdCache[key]; ok {
		return out
	}
	out := render()
	if len(mdCache) >= mdCacheCap {
		clear(mdCache)
	}
	mdCache[key] = out
	return out
}

func renderMarkdownUncached(content string, width int) string {
	return renderWith(getMarkdownRenderer(width), content, width)
}

func renderThinkingUncached(content string, width int) string {
	return renderThinkingWith(getThinkingRenderer(width), content, width)
}

func renderThinkingWith(r *glamour.TermRenderer, content string, width int) string {
	out := renderWith(r, content, width)
	if mutedFg == nil {
		out = faintSGR(out)
	}
	return out
}

var sgrSeq = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// faintSGR adds faint to every SGR that sets attributes, since glamour ignores StylePrimitive.Faint.
func faintSGR(s string) string {
	return sgrSeq.ReplaceAllStringFunc(s, func(seq string) string {
		if seq == "\x1b[m" || seq == "\x1b[0m" {
			return seq
		}
		return "\x1b[2;" + seq[len("\x1b["):]
	})
}

func renderWith(r *glamour.TermRenderer, content string, width int) string {
	if r == nil {
		return content
	}
	rendered, err := r.Render(wrapFencedCode(labelBareFences(escapeRawHTML(unicodeMath(content))), width))
	if err != nil {
		return content
	}
	lines := strings.Split(rendered, "\n")
	for i, ln := range lines {
		if t := trailingPad.ReplaceAllString(ln, ""); t != ln {
			if t != "" {
				t += "\x1b[0m"
			}
			lines[i] = t
		}
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}

var autolinkStart = regexp.MustCompile(`^<(?:[A-Za-z][A-Za-z0-9+.-]*:[^<>\s]*|[^<>\s]+@[^<>\s]+)>`)

// fenceInfo reports whether line is a code fence marker, and the info string after it.
func fenceInfo(line string) (string, bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(trimmed, "```") && !strings.HasPrefix(trimmed, "~~~") {
		return "", false
	}
	return strings.TrimSpace(strings.TrimLeft(trimmed, trimmed[:1])), true
}

// labelBareFences marks unlabeled fenced code as plain text: given no language,
// chroma guesses one from the content and colors prose or program output as code.
func labelBareFences(content string) string {
	lines := strings.Split(content, "\n")
	inFence := false
	for i, line := range lines {
		info, ok := fenceInfo(line)
		if !ok {
			continue
		}
		if !inFence && info == "" {
			lines[i] = strings.TrimRight(line, " \t") + "text"
		}
		inFence = !inFence
	}
	return strings.Join(lines, "\n")
}

// mapFencedLines rewrites each line with fn, which is told whether the line
// sits inside a fenced code block. Fence markers themselves pass through.
func mapFencedLines(content string, fn func(line string, inFence bool) string) string {
	var b strings.Builder
	inFence := false
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		if _, ok := fenceInfo(line); ok {
			inFence = !inFence
			b.WriteString(line)
		} else {
			b.WriteString(fn(line, inFence))
		}
		if i < len(lines)-1 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// wrapFencedCode hard-wraps long lines inside fenced code blocks to the width
// glamour leaves them. Glamour indents code lines but then word-wraps the whole
// document, so an overlong code line breaks with its continuation at column 0
// and the block's left edge goes ragged.
func wrapFencedCode(content string, width int) string {
	limit := width - codeBlockGutter
	if limit < 1 {
		return content
	}
	return mapFencedLines(content, func(line string, inFence bool) string {
		if !inFence || xansi.StringWidth(line) <= limit {
			return line
		}
		return xansi.Wrap(line, limit, "")
	})
}

// escapeRawHTML backslash-escapes < outside code so tag-like text survives:
// glamour strips anything goldmark parses as raw HTML, silently swallowing
// spans like List<String> or <placeholder>. Autolinks keep their brackets.
func escapeRawHTML(content string) string {
	return mapFencedLines(content, func(line string, inFence bool) string {
		if inFence {
			return line
		}
		var b strings.Builder
		escapeRawHTMLLine(&b, line)
		return b.String()
	})
}

// copyCodeSpan copies the inline code span starting at i verbatim. A span runs
// to a matching backtick run; an unmatched run is literal text.
func copyCodeSpan(b *strings.Builder, line string, i int) int {
	n := 0
	for i+n < len(line) && line[i+n] == '`' {
		n++
	}
	if idx := strings.Index(line[i+n:], line[i:i+n]); idx >= 0 {
		b.WriteString(line[i : i+n+idx+n])
		return i + n + idx + n
	}
	b.WriteString(line[i : i+n])
	return i + n
}

func escapeRawHTMLLine(b *strings.Builder, line string) {
	for i := 0; i < len(line); {
		switch line[i] {
		case '`':
			i = copyCodeSpan(b, line, i)
		case '<':
			if autolinkStart.MatchString(line[i:]) || (i > 0 && line[i-1] == '\\') {
				b.WriteByte('<')
			} else {
				b.WriteString("\\<")
			}
			i++
		default:
			b.WriteByte(line[i])
			i++
		}
	}
}
