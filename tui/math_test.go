package tui

import (
	"strings"
	"testing"
)

// Real dollar signs vastly outnumber math in terminal prose, so every one of
// these must survive untouched.
func TestUnicodeMathLeavesDollarsAlone(t *testing.T) {
	cases := []string{
		"it costs $5 and $10",
		"$100-$200",
		"❯ prod-east ($12.50 / $100.00 used)",
		"price range $5 to $10 per hour",
		"export PATH=$HOME/bin",
		"echo $SLURM_NTASKS",
		"run $(date) now",
		"awk prints $1 and $2 per row",
		"a $ b",
		"a lone $ sign",
		"`cost is $5 and $10`",
		"export PATH=$HOME/bin:$PATH",
		"echo $HOME:$PATH",
		"the budget is $500 when tasks=$SLURM_NTASKS",
		// \[ and \] are also how a model escapes a literal bracket in prose.
		"\\[INFO\\] server started",
		"```bash\necho $1 $SLURM_NTASKS\n```",
		// A LaTeX listing is a code sample: the source is the answer, so a
		// fenced block is never converted.
		"```latex\n\\documentclass{article}\n\\[\nE = mc^2\n\\]\n$x_1$\n```",
		"total: $" + strings.Repeat("x", 300) + "$",
	}
	for _, in := range cases {
		if got := unicodeMath(in); got != in {
			t.Errorf("unicodeMath(%q) = %q, want it unchanged", in, got)
		}
	}
}

func TestUnicodeMathInline(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"bare-number", "from $1$ to $1,000,000$", "from 1 to 1,000,000"},
		{"symbol", `250,000 $\rightarrow$ 31,250`, "250,000 → 31,250"},
		{"assignment", "$N = 1,000,000$ by default", "N = 1,000,000 by default"},
		{"frac-tight", `$\frac{N(N+1)}{2}$`, `N(N+1)/2`},
		{"frac-loose", `$\frac{1,000,000 \times 1,000,001}{2}$`, `(1,000,000 × 1,000,001)/2`},
		// Division binds tighter than the implicit product in a denominator.
		{"frac-compound-denominator", `$\frac{1}{2\sigma^2}$`, "1/(2σ²)"},
		{"frac-number-denominator", `$\frac{x}{100}$`, "x/100"},
		{"two-spans", "$x$ and $y$", "x and y"},
		{"paren-delims", `\(a \times b\)`, "a × b"},
		{"greek", `$\alpha + \beta$`, `α + β`},
		{"sqrt", `$\sqrt{2}$`, "√2"},
		{"text-unwrap", `$\text{tasks} = 4$`, "tasks = 4"},
		{"spacing-macros", `$a \, b \! c$`, "a b c"},
		{"unknown-command", `$\foo x$`, "foo x"},
		{"range", "the range $1..1,000,000$", "the range 1..1,000,000"},
		// An unknown command keeps its argument, so an environment name would
		// otherwise land in the text as "beginaligned".
		{"environment", `$\begin{aligned} a = b \end{aligned}$`, "a = b"},
		{"nth-root", `$\sqrt[5]{x}$`, "⁵√x"},
		// Implicit multiplication binds tighter than the division bar, and the
		// operator is a Unicode one by the time the operand is weighed.
		{"unicode-operator-numerator", `$\frac{2\times3}{c}$`, "(2×3)/c"},
	}
	for _, c := range cases {
		if got := unescape(unicodeMath(c.in)); got != c.want {
			t.Errorf("%s: unicodeMath(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestUnicodeMathScripts(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"superscript", "$x^2$", "x²"},
		{"subscript", "$x_1$", "x₁"},
		{"braced-superscript", "$x^{10}$", "x¹⁰"},
		// Commas have no superscript glyph, so the pair falls back together
		// rather than rendering half raised.
		{"mixed-pair-falls-back", `$\sum_{i=1}^{1,000,000} i$`, "∑_(i=1)^(1,000,000) i"},
		{"mappable-pair", "$x_1^2$", "x₁²"},
		// A model may wrap a shell variable in math delimiters; NTASKS is not
		// a subscript of SLURM.
		{"identifier-underscore", "$SLURM_NTASKS = 4$", "SLURM_NTASKS = 4"},
	}
	for _, c := range cases {
		if got := unescape(unicodeMath(c.in)); got != c.want {
			t.Errorf("%s: unicodeMath(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestUnicodeMathDisplay(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{
			"own-line",
			`$$\sum_{i=1}^{1,000,000} i = 500,000,500,000$$`,
			"\n> ∑_(i=1)^(1,000,000) i = 500,000,500,000\n",
		},
		{"bracket-delims", `\[a \times b\]`, "\n> a × b\n"},
		// The delimiters routinely share a line with the equation; matching
		// only a lone marker left the equation raw and quoted the rest of the
		// message.
		{"content-on-opening-line", "$$\\alpha\n$$", "\n> α\n"},
		{"content-on-closing-line", "$$\n\\alpha$$", "\n> α\n"},
		{"fenced-block", "$$\n\\alpha + 1\n$$", "\n> α + 1\n"},
		// A model opens \[ on its own line and closes it several lines later;
		// matching within one line leaves the body raw and shows a bare [.
		{
			"multiline-bracket-block",
			"as\n\n\\[\nf(x) = \\frac{1}{\\sigma \\sqrt{2\\pi}}\n\\exp(-1).\n\\]\n\ndone",
			"as\n\n\n> f(x) = 1/(σ √2π)\n> exp(-1).\n\n\ndone",
		},
		{"multiline-dollars", "$$\nx^2\n$$", "\n> x²\n"},
		// Mid-sentence $$ is inline: splitting it out would break the prose.
		{"inline-not-quoted", `the value $$x^2$$ is`, "the value x² is"},
	}
	for _, c := range cases {
		if got := unescape(unicodeMath(c.in)); got != c.want {
			t.Errorf("%s: unicodeMath(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// A display equation has to be its own block. Without a blank line after it,
// the next prose line is a lazy continuation of the blockquote and glamour
// draws it inside the bar.
func TestUnicodeMathDisplayDoesNotSwallowNextLine(t *testing.T) {
	plain := renderPlain(t, "The formula is:\n$$x^2$$\nand that is the answer.", 60)
	for line := range strings.SplitSeq(plain, "\n") {
		if strings.Contains(line, "and that is the answer.") && strings.Contains(line, "│") {
			t.Errorf("the prose line was pulled into the blockquote:\n%s", plain)
		}
	}
}

// An underscore that survives conversion is re-inserted escaped, so glamour
// cannot pair two of them into emphasis and swallow the text between.
func TestUnicodeMathEscapesEmphasis(t *testing.T) {
	const src = `$SLURM_NTASKS = 4$ and $SLURM_NNODES = 1$`
	if got := unicodeMath(src); !strings.Contains(got, `\_`) {
		t.Errorf("unicodeMath(%q) = %q, want escaped underscores", src, got)
	}
	plain := renderPlain(t, src, 80)
	for _, want := range []string{"SLURM_NTASKS = 4", "SLURM_NNODES = 1"} {
		if !strings.Contains(plain, want) {
			t.Errorf("rendered %q lost %q", plain, want)
		}
	}
}

// Each span is decided independently left-to-right, so a completed span renders
// the same on every streaming tick while the tail is still arriving.
func TestUnicodeMathStreamingPrefixesAreStable(t *testing.T) {
	const full = `sum $1$ to $N$ via $\frac{N(N+1)}{2}$ done`
	done := unicodeMath(`sum $1$ to $N$ via `)
	for i := len(`sum $1$ to $N$ via `); i <= len(full); i++ {
		got := unicodeMath(full[:i])
		if !strings.HasPrefix(got, done) {
			t.Fatalf("prefix %q rendered %q, which drops the settled head %q", full[:i], got, done)
		}
	}
	if !strings.Contains(unescape(unicodeMath(full)), "N(N+1)/2") {
		t.Error("the completed line did not convert")
	}
}

func TestParenthesize(t *testing.T) {
	cases := []struct{ in, want string }{
		{"2", "2"},
		{"N(N+1)", "N(N+1)"},
		{"1,000,000 × 1,000,001", "(1,000,000 × 1,000,001)"},
		{"a+b", "(a+b)"},
		{"-x", "-x"},
	}
	for _, c := range cases {
		if got := parenthesize(c.in); got != c.want {
			t.Errorf("parenthesize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// unescape undoes escapeMarkdown so a test can assert on the readable text.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\\`*_[]~", s[i+1]) >= 0 {
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
