package templates

import (
	"fmt"
	"io"
	"strings"

	"github.com/russross/blackfriday/v2"
)

const linebreak = "\n"

// ASCIIRenderer implements blackfriday.Renderer
var _ blackfriday.Renderer = &ASCIIRenderer{}

// ASCIIRenderer is a blackfriday.Renderer intended for rendering markdown
// documents as plain text, well suited for human reading on terminals.
type ASCIIRenderer struct {
	Indentation string

	listItemCount uint
	listLevel     uint
	lastByte      byte
	// pendingSpace records that the previous inline node ended with source
	// whitespace, so the next inline node is a separate word. Adjacent inline
	// nodes with no whitespace between them in the source ("**-F**/**-f**:")
	// render glued together.
	pendingSpace bool
}

func (r *ASCIIRenderer) out(w io.Writer, s string) {
	if s == "" {
		return
	}
	_, _ = w.Write([]byte(s))
	r.lastByte = s[len(s)-1]
	if r.lastByte == '\n' || r.lastByte == ' ' {
		r.pendingSpace = false
	}
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' }

// separate emits the single space separating this inline node from the
// previous one, when the source had whitespace between them.
func (r *ASCIIRenderer) separate(w io.Writer, leadingSpace bool) {
	if !r.pendingSpace && !leadingSpace {
		return
	}
	switch r.lastByte {
	case 0, '\n', ' ':
		return
	}
	r.out(w, " ")
}

// text renders an inline literal, collapsing internal whitespace runs and
// turning the literal's leading/trailing whitespace into word separators.
func (r *ASCIIRenderer) text(w io.Writer, raw string) {
	if raw == "" {
		return
	}
	content := strings.Join(strings.Fields(raw), " ")
	if content == "" {
		r.pendingSpace = true
		return
	}
	r.separate(w, isSpace(raw[0]))
	r.out(w, content)
	r.pendingSpace = isSpace(raw[len(raw)-1])
}

// render markdown to text
func (r *ASCIIRenderer) RenderNode(w io.Writer, node *blackfriday.Node, entering bool) blackfriday.WalkStatus {
	switch node.Type {
	case blackfriday.Text, blackfriday.Code, blackfriday.HTMLSpan:
		if node.Parent.Type == blackfriday.Link {
			// skip text inside links
			return blackfriday.GoToNext
		}
		r.text(w, string(node.Literal))
	case blackfriday.HorizontalRule, blackfriday.Hardbreak:
		r.out(w, linebreak+"----------"+linebreak)
	case blackfriday.CodeBlock:
		r.out(w, linebreak)
		lines := []string{}
		for line := range strings.SplitSeq(string(node.Literal), linebreak) {
			trimmed := strings.Trim(line, " \t")
			// Adding 4 times of indentation will let blackfriday to accept
			// this literal as Code or CodeBlock again in next invocation
			indented := strings.Repeat(r.Indentation, 4) + trimmed
			lines = append(lines, indented)
		}
		r.out(w, strings.Join(lines, linebreak))
	case blackfriday.Image:
		r.out(w, string(node.LinkData.Destination))
	case blackfriday.Link:
		if entering {
			dest := string(node.LinkData.Destination)
			if strings.HasPrefix(dest, "/") {
				dest = "https://parallelworks.com" + dest
			}
			r.separate(w, false)
			r.out(w, dest)
		}
	case blackfriday.Paragraph:
		if r.listLevel == 0 {
			r.out(w, linebreak)
		}
	case blackfriday.List:
		if entering {
			r.out(w, linebreak)
			r.listLevel++
		} else {
			r.listLevel--
			r.listItemCount = 0
		}
	case blackfriday.Item:
		if entering {
			r.listItemCount++
			for i := 0; uint(i) < r.listLevel; i++ {
				r.out(w, r.Indentation)
			}
			if node.ListFlags&blackfriday.ListTypeOrdered != 0 {
				r.out(w, fmt.Sprintf("%d. ", r.listItemCount))
			} else {
				r.out(w, "* ")
			}
		} else {
			r.out(w, linebreak)
		}
	default:
		r.out(w, strings.Trim(string(node.Literal), " \n\t"))
	}
	return blackfriday.GoToNext
}

// RenderHeader writes document preamble and TOC if requested.
func (r *ASCIIRenderer) RenderHeader(w io.Writer, ast *blackfriday.Node) {

}

// RenderFooter writes document footer.
func (r *ASCIIRenderer) RenderFooter(w io.Writer, ast *blackfriday.Node) {
	_, _ = io.WriteString(w, "\n")
}
