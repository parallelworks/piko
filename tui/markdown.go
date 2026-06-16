package tui

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
)

var (
	mdRenderer      *glamour.TermRenderer
	mdRendererWidth int
	mdDark          bool
)

// trailingPad matches a trailing run of styled whitespace — glamour pads every
// line out to the wrap width with individually-ANSI-wrapped spaces, which bleeds
// visually (and into adjacent printed lines). We strip it per line.
var trailingPad = regexp.MustCompile(`(?:\x1b\[[0-9;]*m|[ \t])+$`)

// DetectColorScheme queries the terminal for dark/light background.
// Must be called BEFORE starting the BubbleTea program.
func DetectColorScheme() {
	mdDark = lipgloss.HasDarkBackground()
}

// markdownStyle returns a glamour style derived from the dark/light theme but
// with heading markdown markers (## , ### …) stripped and the document margin
// removed, for a clean look. The built-in themes render
// headings with their literal hash markers and indent the whole document.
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

// RenderMarkdown renders markdown content to styled terminal text.
func RenderMarkdown(content string, width int) string {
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
