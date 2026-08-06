package tui

import (
	"os"
	"regexp"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/glamour/styles"
)

var (
	mdRenderer      *glamour.TermRenderer
	mdRendererWidth int
	mdDark          bool
)

// trailingPad strips glamour's per-line padding (individually ANSI-wrapped spaces that bleed into adjacent printed lines).
var trailingPad = regexp.MustCompile(`(?:\x1b\[[0-9;]*m|[ \t])+$`)

// DetectColorScheme queries the terminal for dark/light background.
// Must be called BEFORE starting the BubbleTea program.
func DetectColorScheme() {
	mdDark = lipgloss.HasDarkBackground(os.Stdin, os.Stdout)
}

// bandColor is the subtle grey behind the user's own messages and an expanded
// tool run, chosen per background so it never renders dark-on-dark on a light
// terminal.
func bandColor() string {
	if mdDark {
		return "237"
	}
	return "253"
}

// userBandStyle is the band behind the user's own messages. The foreground is
// left to the terminal default, which contrasts with either band.
func userBandStyle() lipgloss.Style {
	return lipgloss.NewStyle().Background(lipgloss.Color(bandColor()))
}

// bandSGR is bandColor as a raw escape, for paintBackground.
func bandSGR() string { return "\x1b[48;5;" + bandColor() + "m" }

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
	// matching how Codex/Claude render `code` spans.
	codeColor := "31" // deep sky blue on light backgrounds
	if dark {
		codeColor = "117" // light sky blue on dark backgrounds
	}
	cfg.Code.BackgroundColor = nil
	cfg.Code.Prefix = ""
	cfg.Code.Suffix = ""
	cfg.Code.Color = &codeColor

	return cfg
}

func getMarkdownRenderer(width int) *glamour.TermRenderer {
	if mdRenderer != nil && mdRendererWidth == width {
		return mdRenderer
	}
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(markdownStyle(mdDark)),
		glamour.WithWordWrap(width),
	)
	if err != nil {
		return nil
	}
	mdRenderer = r
	mdRendererWidth = width
	return r
}

// mdCache memoizes rendered markdown: glamour is by far the most expensive
// step of a transcript rebuild, and re-seeding a viewed conversation re-renders
// every assistant message. Keyed by content, valid for one width; bounded so a
// long session cannot grow it unchecked.
var (
	mdCache      = map[string]string{}
	mdCacheWidth int
	mdCacheCap   = 512
)

// RenderMarkdown renders markdown content to styled terminal text, memoized
// per width.
func RenderMarkdown(content string, width int) string {
	if width != mdCacheWidth {
		mdCache = map[string]string{}
		mdCacheWidth = width
	}
	if out, ok := mdCache[content]; ok {
		return out
	}
	out := renderMarkdownUncached(content, width)
	if len(mdCache) >= mdCacheCap {
		mdCache = map[string]string{}
	}
	mdCache[content] = out
	return out
}

func renderMarkdownUncached(content string, width int) string {
	r := getMarkdownRenderer(width)
	if r == nil {
		return content
	}
	rendered, err := r.Render(content)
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
