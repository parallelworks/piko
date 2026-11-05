package tui

import (
	"regexp"
	"strings"
	"testing"
)

func resetMarkdownCache(t *testing.T) {
	t.Helper()
	cache := mdCache
	t.Cleanup(func() { mdCache = cache })
	mdCache = map[markdownCacheKey]string{}
}

func TestRenderMarkdownMemoized(t *testing.T) {
	resetMarkdownCache(t)

	first := RenderMarkdown("# memo *test*", 60)
	if got := RenderMarkdown("# memo *test*", 60); got != first {
		t.Fatal("second render differs from the first")
	}
	// A poisoned entry proves the second call is served from the cache rather
	// than re-rendered into the same bytes.
	mdCache[markdownCacheKey{content: "# memo *test*", width: 60, dark: mdDark}] = "from the cache"
	if got := RenderMarkdown("# memo *test*", 60); got != "from the cache" {
		t.Fatalf("render at the cached width = %q, want the cached value", got)
	}

	if got := RenderMarkdown("# memo *test*", 40); got == "from the cache" {
		t.Fatal("a new width served the previous width's render")
	}
	if got := RenderMarkdown("# memo *test*", 60); got != "from the cache" {
		t.Fatal("rendering another width evicted an unchanged message")
	}
	if got := RenderThinking("# memo *test*", 60); got == "from the cache" {
		t.Fatal("thinking reused the regular markdown style")
	}
	if got := RenderMarkdown("# different *text*", 60); got == "from the cache" {
		t.Fatal("different content reused the previous render")
	}
}

var stripANSI = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func renderPlain(t *testing.T, src string, width int) string {
	t.Helper()
	resetMarkdownCache(t)
	return stripANSI.ReplaceAllString(RenderMarkdown(src, width), "")
}

// Tag-like text must render literally instead of being stripped as raw HTML.
func TestRenderMarkdownKeepsAngleBracketText(t *testing.T) {
	plain := renderPlain(t, "The generic type is List<String> and use <br> tags.", 80)
	for _, want := range []string{"List<String>", "<br>"} {
		if !strings.Contains(plain, want) {
			t.Errorf("rendered output %q lost %q", plain, want)
		}
	}
}

// Single newlines are how models separate lines; they must not be joined into
// one paragraph.
func TestRenderMarkdownPreservesSingleNewlines(t *testing.T) {
	plain := renderPlain(t, "**Step 1:** do this\n**Step 2:** do that", 80)
	lines := strings.Split(plain, "\n")
	var one, two int
	for i, ln := range lines {
		if strings.Contains(ln, "Step 1:") {
			one = i
		}
		if strings.Contains(ln, "Step 2:") {
			two = i
		}
	}
	if one == two {
		t.Fatalf("both steps rendered on one line: %q", plain)
	}
}

func TestRenderMarkdownBareURLParens(t *testing.T) {
	cases := []struct {
		name, src, want string
	}{
		{"closing paren then comma", "PR (https://example.com/pull/1), done", "https://example.com/pull/1"},
		{"closing paren then period", "PR (https://example.com/pull/1).", "https://example.com/pull/1"},
		{"closing paren", "PR (https://example.com/pull/1) done", "https://example.com/pull/1"},
		{"balanced parens", "see https://en.wikipedia.org/wiki/Go_(language), ok", "https://en.wikipedia.org/wiki/Go_(language)"},
		{"balanced parens inside parens", "(https://en.wikipedia.org/wiki/Go_(language)), ok", "https://en.wikipedia.org/wiki/Go_(language)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetMarkdownCache(t)
			m := osc8Re.FindStringSubmatch(RenderMarkdown(tc.src, 120))
			if m == nil {
				t.Fatalf("no link rendered for %q", tc.src)
			}
			if uri, text := m[1], stripANSI.ReplaceAllString(m[2], ""); uri != tc.want || text != tc.want {
				t.Errorf("link = %q (text %q), want %q", uri, text, tc.want)
			}
		})
	}
}

// A long line in a fenced block must wrap with every continuation still inside
// the block's gutter, or the block's left edge goes ragged.
func TestRenderMarkdownKeepsCodeBlockGutter(t *testing.T) {
	const width = 60
	long := strings.Repeat("premise design review words ", 6)
	plain := renderPlain(t, "Prompt:\n\n```text\n"+long+"\n```", width)

	var body []string
	for ln := range strings.SplitSeq(plain, "\n") {
		if strings.Contains(ln, "premise") {
			body = append(body, ln)
		}
	}
	if len(body) < 2 {
		t.Fatalf("expected the long code line to wrap, got %d line(s):\n%s", len(body), plain)
	}
	for i, ln := range body {
		if !strings.HasPrefix(ln, strings.Repeat(" ", codeBlockGutter)) {
			t.Errorf("code line %d lost the gutter: %q", i, ln)
		}
		if w := len([]rune(ln)); w > width {
			t.Errorf("code line %d is %d wide, want <= %d: %q", i, w, width, ln)
		}
	}
}

func TestWrapFencedCode(t *testing.T) {
	// Only fenced content wraps; prose outside is glamour's job.
	prose := strings.Repeat("x", 40)
	if got := wrapFencedCode(prose, 20); got != prose {
		t.Errorf("prose outside a fence was rewrapped: %q", got)
	}
	src := "```\n" + strings.Repeat("y", 40) + "\n```"
	got := wrapFencedCode(src, 20)
	for ln := range strings.SplitSeq(got, "\n") {
		if len(ln) > 20-codeBlockGutter {
			t.Errorf("fenced line wider than the limit: %q", ln)
		}
	}
	// A width at or under the gutter leaves the content alone rather than
	// wrapping to a nonsense limit.
	if got := wrapFencedCode(src, codeBlockGutter); got != src {
		t.Errorf("degenerate width altered the content: %q", got)
	}
}

// A fence still open mid-stream renders as a code block, whose overlong lines
// must be wrapped since the transcript ellipsizes anything past the margin.
func TestRenderAssistantWrapsOpenFence(t *testing.T) {
	a := &assistantItem{raw: "```text\n" + strings.Repeat("z", 200), streaming: true}
	renderAssistant(a, 40)
	for ln := range strings.SplitSeq(stripANSI.ReplaceAllString(a.rendered, ""), "\n") {
		if len([]rune(ln)) > 40 {
			t.Fatalf("streaming line is %d wide, want <= 40: %q", len([]rune(ln)), ln)
		}
	}
}

func TestLabelBareFences(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"bare", "```\nx\n```", "```text\nx\n```"},
		{"labeled", "```go\nx\n```", "```go\nx\n```"},
		{"tilde", "~~~\nx\n~~~", "~~~text\nx\n~~~"},
		{"trailing-space", "```  \nx\n```", "```text\nx\n```"},
		{"indented", "  ```\n  x\n  ```", "  ```text\n  x\n  ```"},
		{"second-block", "```go\nx\n```\n\n```\ny\n```", "```go\nx\n```\n\n```text\ny\n```"},
	}
	for _, c := range cases {
		if got := labelBareFences(c.in); got != c.want {
			t.Errorf("%s: labelBareFences(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// Chroma guesses a language for an unlabeled block; for prose it picked GDScript,
// boxing the bullet in red as an error and coloring from the apostrophe as a string.
func TestRenderMarkdownBareFenceIsPlain(t *testing.T) {
	resetMarkdownCache(t)
	const line = "● I'll guard the parse and return the error."
	out := RenderMarkdown("```\n> add error handling to the config loader\n\n"+line+"\n```", 80)
	if !strings.Contains(out, line) {
		t.Errorf("the line was split into highlighted tokens: %q", out)
	}
	if strings.Contains(out, "\x1b[48;") {
		t.Errorf("part of the block got a background color: %q", out)
	}
}

func TestEscapeRawHTML(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"tag", "a <placeholder> b", `a \<placeholder> b`},
		{"already-escaped", `a \<p> b`, `a \<p> b`},
		{"autolink", "see <https://example.com> now", "see <https://example.com> now"},
		{"email-autolink", "mail <a@b.com> now", "mail <a@b.com> now"},
		{"inline-code", "use `a <b>` here", "use `a <b>` here"},
		{"unmatched-backtick", "a ` and <b>", "a ` and \\<b>"},
		{"fence", "```java\nList<String> xs;\n```", "```java\nList<String> xs;\n```"},
		{"after-fence", "```\nx\n```\nuse <p>", "```\nx\n```\nuse \\<p>"},
		{"lone-lt", "a < b", `a \< b`},
	}
	for _, c := range cases {
		if got := escapeRawHTML(c.in); got != c.want {
			t.Errorf("%s: escapeRawHTML(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// The cache is bounded, so a long session cannot grow it unchecked.
func TestRenderMarkdownCacheBounded(t *testing.T) {
	resetMarkdownCache(t)
	capacity := mdCacheCap
	t.Cleanup(func() { mdCacheCap = capacity })
	mdCacheCap = 2

	RenderMarkdown("one", 60)
	RenderMarkdown("one", 40)
	RenderThinking("one", 60)
	if len(mdCache) > mdCacheCap {
		t.Fatalf("cache holds %d entries, want at most %d", len(mdCache), mdCacheCap)
	}
}

func TestRenderMarkdownSeparatesColorSchemes(t *testing.T) {
	resetMarkdownCache(t)
	setDark(t, false)
	const body = "# Title\n\nSome **text** and `code`."
	light := RenderMarkdown(body, 60)
	lightThinking := RenderThinking(body, 60)
	mdDark = true
	dark := RenderMarkdown(body, 60)
	darkThinking := RenderThinking(body, 60)
	if dark == light {
		t.Fatal("changing the color scheme reused a previous style")
	}
	if want := renderWith(newRenderer(markdownStyle(true), 60), body, 60); dark != want {
		t.Fatal("dark markdown differs from a fresh renderer")
	}
	if want := renderThinkingWith(newRenderer(thinkingMarkdownStyle(true), 60), body, 60); darkThinking != want {
		t.Fatal("dark thinking differs from a fresh renderer")
	}
	mdDark = false
	if RenderMarkdown(body, 60) != light || RenderThinking(body, 60) != lightThinking {
		t.Fatal("returning to the light scheme changed the output")
	}
}
