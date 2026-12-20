package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v3"
	"github.com/alecthomas/chroma/v3/styles"
	"github.com/charmbracelet/x/ansi"
)

var (
	bgRe = regexp.MustCompile(`48;2;\d+;\d+;\d+`)
	fgRe = regexp.MustCompile(`38;2;\d+;\d+;\d+`)
)

func editArgs(t *testing.T, old, new string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"path": "a.go", "old_string": old, "new_string": new})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// bashArgs is a Bash call whose command spans the given number of source lines.
func bashArgs(t *testing.T, lines int) string {
	t.Helper()
	var cmd strings.Builder
	for i := 1; i <= lines; i++ {
		fmt.Fprintf(&cmd, "echo \"=== step %d ===\"; ls /workspaces/core/packages | wc -l;\n", i)
	}
	b, err := json.Marshal(map[string]string{"command": cmd.String()})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeArgs(t *testing.T, path, content string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"path": path, "content": content})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func setDark(t *testing.T, dark bool) {
	t.Helper()
	prev := mdDark
	mdDark = dark
	t.Cleanup(func() { mdDark = prev })
}

// gutterRe matches the line-number column a numbered diff puts before the marker.
var gutterRe = regexp.MustCompile(`^\d+ +`)

// diffLine returns the first rendered line whose visible text starts with prefix,
// e.g. "- ", "+ ", or "ctx", skipping the indent and any line-number gutter.
func diffLine(out, prefix string) string {
	for ln := range strings.SplitSeq(out, "\n") {
		text := gutterRe.ReplaceAllString(strings.TrimLeft(ansi.Strip(ln), " "), "")
		if strings.HasPrefix(text, prefix) {
			return ln
		}
	}
	return ""
}

// rawLineWith returns the first rendered line (ANSI intact) whose visible text contains substr.
func rawLineWith(out, substr string) string {
	for ln := range strings.SplitSeq(out, "\n") {
		if strings.Contains(ansi.Strip(ln), substr) {
			return ln
		}
	}
	return ""
}

// codeFgs returns the distinct foregrounds on a diff line minus the marker's, so an
// assertion about syntax highlighting cannot be satisfied by the +/- color alone.
func codeFgs(t *testing.T, out, prefix string, side diffSide) []string {
	t.Helper()
	mark := fgRe.FindString(lipgloss.NewStyle().Foreground(side.markFg).Render("x"))
	if mark == "" {
		t.Fatal("marker foreground did not render an SGR")
	}
	line := diffLine(out, prefix)
	if line == "" {
		t.Fatalf("no %q line in:\n%s", prefix, ansi.Strip(out))
	}
	var got []string
	for _, f := range distinct(fgRe, line) {
		if f != mark {
			got = append(got, f)
		}
	}
	return got
}

func distinct(re *regexp.Regexp, s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range re.FindAllString(s, -1) {
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func TestSplitTokens(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"max(width-6, 8)", []string{"max", "(", "width", "-", "6", ", ", "8", ")"}},
		{"cd_1", []string{"cd_1"}},
		{"a == b", []string{"a", " == ", "b"}},
		{"", nil},
	}
	for _, c := range cases {
		got := splitTokens(c.in)
		if strings.Join(got, "\x00") != strings.Join(c.want, "\x00") {
			t.Errorf("splitTokens(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestWordSegments(t *testing.T) {
	o, n := wordSegments("max(width-6, 8)", "max(width-4, 8)")
	// Only the "6" -> "4" token differs.
	for i, tok := range o.toks {
		if want := tok == "6"; o.changed[i] != want {
			t.Errorf("old token %q changed=%v, want %v", tok, o.changed[i], want)
		}
	}
	for i, tok := range n.toks {
		if want := tok == "4"; n.changed[i] != want {
			t.Errorf("new token %q changed=%v, want %v", tok, n.changed[i], want)
		}
	}

	// Pure insertion: every new-only token is flagged, the shared one is not.
	o, n = wordSegments("foo", "foo bar")
	if len(o.changed) != 1 || o.changed[0] {
		t.Errorf("removed side should be unchanged, got %+v", o)
	}
	if got := n.toks; len(got) != 3 || got[0] != "foo" {
		t.Fatalf("new tokens = %q", got)
	}
	if n.changed[0] || !n.changed[1] || !n.changed[2] {
		t.Errorf("new changed flags = %v, want [false true true]", n.changed)
	}
}

// runeMask must line up one flag per rune of the reconstructed line.
func TestRuneMask(t *testing.T) {
	o, _ := wordSegments("width-6", "width-4")
	line := strings.Join(o.toks, "")
	mask := o.runeMask()
	if len(mask) != len([]rune(line)) {
		t.Fatalf("mask len %d != line runes %d", len(mask), len([]rune(line)))
	}
	// The trailing "6" (last rune) is the only change.
	for i := range mask {
		if want := i == len([]rune(line))-1; mask[i] != want {
			t.Errorf("rune %d (%q) changed=%v, want %v", i, string([]rune(line)[i]), mask[i], want)
		}
	}
}

// Context lines are syntax-highlighted like the rest of the diff, but keep a dim gutter
// and no background so they stay visibly unchanged.
func TestRenderEditDiffContextIsHighlighted(t *testing.T) {
	setDark(t, true)
	out := renderEditDiff("EditFile", editArgs(t,
		"func add(a int) int {\nreturn 1", "func add(a int) int {\nreturn 2"), 80, 0)

	ctx := diffLine(out, "func")
	if ctx == "" {
		t.Fatalf("no context line rendered:\n%s", ansi.Strip(out))
	}
	if bgRe.MatchString(ctx) {
		t.Errorf("context line should have no background:\n%q", ctx)
	}
	if got := distinct(fgRe, ctx); len(got) < 2 {
		t.Errorf("context line should be syntax-highlighted, got %d foregrounds: %v", len(got), got)
	}
}

// A line shared by old_string and new_string renders once as a context line,
// never duplicated as a red removal and a green addition.
func TestRenderEditDiffContext(t *testing.T) {
	out := renderEditDiff("EditFile", editArgs(t, "alpha\nfoo\nbeta", "alpha\nbar\nbeta"), 80, 0)

	counts := map[string]int{}
	for ln := range strings.SplitSeq(ansi.Strip(out), "\n") {
		counts[strings.TrimSpace(ln)]++
	}
	if counts["alpha"] != 1 || counts["beta"] != 1 {
		t.Errorf("shared lines should appear once as context; got alpha=%d beta=%d\n%s",
			counts["alpha"], counts["beta"], ansi.Strip(out))
	}
	if counts["- foo"] != 1 || counts["+ bar"] != 1 {
		t.Errorf("changed lines missing; got -foo=%d +bar=%d\n%s",
			counts["- foo"], counts["+ bar"], ansi.Strip(out))
	}
	for _, bad := range []string{"- alpha", "+ alpha", "- beta", "+ beta"} {
		if counts[bad] != 0 {
			t.Errorf("context line wrongly colored: %q\n%s", bad, ansi.Strip(out))
		}
	}
}

// The changed token carries the brighter "word" background; the rest of the line
// carries the base block background — so each changed line has >= 2 backgrounds.
func TestRenderEditDiffWordHighlight(t *testing.T) {
	setDark(t, true)
	out := renderEditDiff("EditFile", editArgs(t, "limit := max(width-6, 8)", "limit := max(width-4, 8)"), 80, 0)

	if got := distinct(bgRe, diffLine(out, "- ")); len(got) < 2 {
		t.Errorf("removed line should have base + word backgrounds, got %d: %v", len(got), got)
	}
	if got := distinct(bgRe, diffLine(out, "+ ")); len(got) < 2 {
		t.Errorf("added line should have base + word backgrounds, got %d: %v", len(got), got)
	}
}

// Added code is syntax-highlighted; removed code is not, because the lexer describes
// the new file.
func TestRenderEditDiffSyntax(t *testing.T) {
	setDark(t, true)
	theme := activeDiffTheme()
	out := renderEditDiff("EditFile", editArgs(t, "return foo(1)", "return bar(2)"), 80, 0)

	if got := codeFgs(t, out, "+ ", theme.add); len(got) < 2 {
		t.Errorf("added line should be syntax-highlighted, got %d foregrounds: %v", len(got), got)
	}
	if got := codeFgs(t, out, "- ", theme.del); len(got) != 1 {
		t.Errorf("removed line should be one flat foreground, got %d: %v", len(got), got)
	}
}

// The +/- marker and its gutter carry markFg, distinct from any color on the code.
func TestRenderEditDiffMarkerColor(t *testing.T) {
	setDark(t, true)
	theme := activeDiffTheme()
	out := renderEditDiff("EditFile", editArgs(t, "x := 1", "x := 2"), 80, 41)

	for _, tc := range []struct {
		prefix string
		side   diffSide
	}{{"- ", theme.del}, {"+ ", theme.add}} {
		mark := fgRe.FindString(lipgloss.NewStyle().Foreground(tc.side.markFg).Render("x"))
		line := rawLineWith(out, strings.TrimSuffix(tc.prefix, " "))
		if !strings.Contains(line, mark) {
			t.Errorf("%q line missing marker foreground %s:\n%q", tc.prefix, mark, line)
		}
		for _, f := range codeFgs(t, out, tc.prefix, tc.side) {
			if f == mark {
				t.Errorf("%q code shares the marker foreground %s", tc.prefix, mark)
			}
		}
	}
}

// A word-level change shifts the syntax color of the run it covers away from the
// background: monokai's #ae81ff brightens to #c4a4ff on dark.
func TestRenderEditDiffEmphasisLift(t *testing.T) {
	setDark(t, true)
	theme := activeDiffTheme()
	out := renderEditDiff("EditFile", editArgs(t, "return foo(1)", "return foo(2)"), 80, 0)

	added := codeFgs(t, out, "+ ", theme.add)
	lifted := fgRe.FindString(lipgloss.NewStyle().Foreground(lipgloss.Color("#c4a4ff")).Render("x"))
	plain := fgRe.FindString(lipgloss.NewStyle().Foreground(lipgloss.Color("#ae81ff")).Render("x"))
	if !slices.Contains(added, lifted) {
		t.Errorf("changed number should carry the lifted color %s, got %v", lifted, added)
	}
	if slices.Contains(added, plain) {
		t.Errorf("changed number kept its unlifted color %s", plain)
	}
}

// The lift has to move away from the scheme's background, or the emphasized token is the
// least legible thing on the line. Per-channel direction is what a sign flip trips.
func TestLiftHexMovesAwayFromBackground(t *testing.T) {
	// The empty hex marks a rune the style left uncolored; it has to stay empty so codeFg wins.
	for _, lift := range []float64{emphasisLift, -emphasisLift} {
		if got := liftHex("", lift); got != "" {
			t.Errorf("liftHex(%q, %v) = %q, want %q", "", lift, got, "")
		}
	}

	const src = "#8f8d7f"
	for _, tc := range []struct {
		name     string
		lift     float64
		brighter bool
	}{
		{"dark lifts toward white", emphasisLift, true},
		{"light lifts toward black", -emphasisLift, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// codeLine feeds the result back to lipgloss.Color, so it has to stay a hex.
			got := liftHex(src, tc.lift)
			if !regexp.MustCompile(`^#[0-9a-f]{6}$`).MatchString(got) {
				t.Fatalf("liftHex(%q, %v) = %q, want #rrggbb", src, tc.lift, got)
			}
			from, to := chroma.ParseColour(src), chroma.ParseColour(got)
			for _, ch := range []struct {
				name     string
				from, to uint8
			}{
				{"red", from.Red(), to.Red()},
				{"green", from.Green(), to.Green()},
				{"blue", from.Blue(), to.Blue()},
			} {
				if tc.brighter && ch.to <= ch.from {
					t.Errorf("%s: %d -> %d, want brighter", ch.name, ch.from, ch.to)
				}
				if !tc.brighter && ch.to >= ch.from {
					t.Errorf("%s: %d -> %d, want darker", ch.name, ch.from, ch.to)
				}
			}
		})
	}
}

func TestPerRuneHexDiscardsTokensOnLexingFailure(t *testing.T) {
	lexer := chroma.MustNewLexer(&chroma.Config{Name: "test"}, func() chroma.Rules {
		return chroma.Rules{
			"root": {
				{Pattern: "a", Type: chroma.Keyword},
				{Pattern: "b", Mutator: chroma.MutatorFunc(func(*chroma.LexerState) error {
					return errors.New("lexing failed")
				})},
			},
		}
	})
	style := styles.Get("monokai")
	if got := perRuneHex(lexer, style, "a"); len(got) != 1 || got[0] == "" {
		t.Fatalf("the first token should be highlighted, got %v", got)
	}
	if got := perRuneHex(lexer, style, "ab"); got != nil {
		t.Errorf("failed lexing should fall back to plain text, got %v", got)
	}
}

// A tab-indented change must still pad the block to exactly the width: lipgloss
// expands tabs to spaces, so the measurement has to expand them too.
func TestRenderEditDiffBlockWidth(t *testing.T) {
	setDark(t, true)
	out := renderEditDiff("EditFile", editArgs(t, "\tfoo(1)", "\tfoo(2)"), 60, 0)
	for ln := range strings.SplitSeq(out, "\n") {
		if !bgRe.MatchString(ln) { // only background-filled block lines are padded
			continue
		}
		if w := ansi.StringWidth(ansi.Strip(ln)); w != 60 {
			t.Errorf("block line width = %d, want 60:\n%q", w, ln)
		}
	}
}

// Context lines have no background; only changed lines get one. Toggling the
// terminal theme changes the chosen colors.
func TestRenderEditDiffTheme(t *testing.T) {
	args := editArgs(t, "ctx\nfoo", "ctx\nbar")

	setDark(t, true)
	darkDel := diffLine(renderEditDiff("EditFile", args, 80, 0), "- ")

	setDark(t, false)
	light := renderEditDiff("EditFile", args, 80, 0)
	lightDel := diffLine(light, "- ")

	darkBg, lightBg := distinct(bgRe, darkDel), distinct(bgRe, lightDel)
	if len(darkBg) == 0 || len(lightBg) == 0 || darkBg[0] == lightBg[0] {
		t.Errorf("themes should pick different removed backgrounds: dark=%v light=%v", darkBg, lightBg)
	}
	if ctx := diffLine(light, "ctx"); bgRe.MatchString(ctx) {
		t.Errorf("context line should have no background:\n%q", ctx)
	}
}

func TestEditSummary(t *testing.T) {
	tests := []struct {
		name string
		tool string
		args string
		want string
	}{
		{"replace counts both sides", "EditFile", editArgs(t, "a\nb\nc", "x\ny\nz"), "Added 3 lines, removed 3 lines"},
		{"singular reads naturally", "EditFile", editArgs(t, "a", "b"), "Added 1 line, removed 1 line"},
		{"pure insertion omits removed", "EditFile", editArgs(t, "a", "a\nb\nc"), "Added 2 lines"},
		{"pure deletion omits added", "EditFile", editArgs(t, "a\nb\nc", "a"), "Removed 2 lines"},
		{"no change has nothing to say", "EditFile", editArgs(t, "a", "a"), ""},
		{"write names the file", "WriteFile", writeArgs(t, "greet.go", "package main\nfunc main() {}"), "Wrote 2 lines to greet.go"},
		{"write without a path", "WriteFile", `{"content":"one\ntwo"}`, "Wrote 2 lines"},
		{"write of an empty file", "WriteFile", `{"path":"e.go","content":""}`, "Wrote 0 lines to e.go"},
		// No content argument: fall back rather than claim "Wrote 0 lines".
		{"write with no content argument", "WriteFile", `{"path":"e.go"}`, ""},
		{"other tools have no summary", "Bash", `{"command":"ls"}`, ""},
		{"invalid json", "EditFile", `not json`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ansi.Strip(editSummary(tt.tool, tt.args, plainText)); got != tt.want {
				t.Errorf("editSummary(%s) = %q, want %q", tt.tool, got, tt.want)
			}
		})
	}
}

// The count carries the bold SGR; the words around it stay plain.
func TestEditSummaryBoldsTheCount(t *testing.T) {
	got := editSummary("EditFile", editArgs(t, "a", "b"), boldText)
	if !strings.Contains(got, "\x1b[1m") {
		t.Errorf("expected a bold count, got %q", got)
	}
}

// The counts describe the whole edit, not the diff capped at maxEditDiffLines.
func TestEditSummaryCountsPastTheDiffCap(t *testing.T) {
	var b strings.Builder
	for i := range maxEditDiffLines + 15 {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	got := ansi.Strip(editSummary("EditFile", editArgs(t, "", b.String()), plainText))
	if want := fmt.Sprintf("Added %d lines", maxEditDiffLines+15); got != want {
		t.Errorf("editSummary = %q, want %q", got, want)
	}
}

// A new file (WriteFile) renders a 1..N line-number gutter with no +/- markers and
// no diff background — just numbered, syntax-highlighted content.
func TestRenderWriteFileNumbered(t *testing.T) {
	setDark(t, true)
	out := renderEditDiff("WriteFile", writeArgs(t, "hello.go", "package main\nfunc main() {}"), 80, 0)
	plain := ansi.Strip(out)

	if !strings.Contains(plain, "1  package") || !strings.Contains(plain, "2  func") {
		t.Errorf("missing 1..N line-number gutter:\n%s", plain)
	}
	if strings.Contains(plain, "+ ") || strings.Contains(plain, "- ") {
		t.Errorf("new file should have no +/- markers:\n%s", plain)
	}
	for ln := range strings.SplitSeq(out, "\n") {
		if strings.Contains(ansi.Strip(ln), "package") && bgRe.MatchString(ln) {
			t.Errorf("new-file content should have no background:\n%q", ln)
		}
	}
}

// An EditFile with a known start line renders real file line numbers alongside the
// still-colored +/- diff.
func TestRenderEditFileNumbered(t *testing.T) {
	setDark(t, true)
	out := renderEditDiff("EditFile", editArgs(t, "x := 1\ny := 2", "x := 3\ny := 4"), 80, 41)
	plain := ansi.Strip(out)

	for _, n := range []string{"41", "42"} { // hunk spans file lines 41..42
		if !strings.Contains(plain, n) {
			t.Errorf("missing line number %s:\n%s", n, plain)
		}
	}
	if !strings.Contains(plain, "- x := 1") || !strings.Contains(plain, "+ x := 3") {
		t.Errorf("numbered edit lost its +/- lines:\n%s", plain)
	}
	if len(distinct(bgRe, out)) == 0 {
		t.Error("numbered edit diff lost its red/green backgrounds")
	}
	// The gutter shares the changed line's background: after the plain indent, the
	// removed line opens with a background SGR that covers the line number.
	del := rawLineWith(out, "- x := 1")
	if after := strings.TrimPrefix(del, resultIndent); !regexp.MustCompile(`^\x1b\[[0-9;]*48;2;`).MatchString(after) {
		t.Errorf("line-number gutter not covered by the diff background:\n%q", del)
	}
}

// A WriteFile larger than maxWriteDiffLines renders exactly maxWriteDiffLines lines plus an
// accurate "… +N more lines" indicator.
func TestRenderWriteFileDiffTruncates(t *testing.T) {
	lines := make([]string, maxWriteDiffLines+15)
	for i := range lines {
		lines[i] = "line " + strconv.Itoa(i)
	}
	content := strings.Join(lines, "\n")
	out := renderEditDiff("WriteFile", writeArgs(t, "a.go", content), 80, 0)

	// maxWriteDiffLines content lines + 1 "... more lines" line.
	got := strings.Split(ansi.Strip(out), "\n")
	if len(got) != maxWriteDiffLines+1 {
		t.Fatalf("got %d visible lines, want %d", len(got), maxWriteDiffLines+1)
	}
	if !strings.Contains(got[len(got)-1], "+15 more lines") {
		t.Errorf("last line = %q, want it to mention +15 more lines", got[len(got)-1])
	}
}

func TestRenderWriteFileDiffWrapsLongLinesWithinTheCap(t *testing.T) {
	long := strings.Repeat("x", 100)
	lines := make([]string, maxWriteDiffLines)
	for i := range lines {
		lines[i] = long
	}
	got := strings.Split(ansi.Strip(renderEditDiff("WriteFile", writeArgs(t, "a.txt", strings.Join(lines, "\n")), 80, 0)), "\n")
	// 80 columns less the indent and the " 1  " gutter leave 72 a row.
	if want := []string{resultIndent + " 1  " + long[:72], resultIndent + "    " + long[72:]}; !slices.Equal(got[:2], want) {
		t.Errorf("first rows = %q, want %q", got[:2], want)
	}
	if len(got) != maxWriteDiffLines+1 || !strings.Contains(got[len(got)-1], "+50 more lines") {
		t.Errorf("got %d rows ending %q, want %d ending +50 more lines", len(got), got[len(got)-1], maxWriteDiffLines+1)
	}
}

func TestWrappedDiffRowsKeepTheirColors(t *testing.T) {
	fg := []string{"#111111", "#111111", "#111111", "#222222", "#222222", "#222222"}
	mask := []bool{false, false, false, true, true, true}
	style := func(hex string, changed bool) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Underline(changed)
	}
	want := []string{style("#111111", false).Render("abc"), style("#222222", true).Render("def")}
	if got := wrapStyled("abcdef", 3, fg, mask, style); !slices.Equal(got, want) {
		t.Errorf("rows = %q, want %q", got, want)
	}
}

func TestCapDiffLines(t *testing.T) {
	cases := []struct {
		in      string
		max     int
		pre     string
		dropped int
	}{
		{"a\nb\nc", 2, "a\nb", 1},
		{"a\nb\nc\n", 2, "a\nb", 2},  // trailing newline counts c as a line
		{"a\nb\nc", 5, "a\nb\nc", 0}, // under cap
		{"a\nb\nc", 3, "a\nb\nc", 0}, // exactly cap
		{"", 5, "", 0},
		{"only", 5, "only", 0},
	}
	for _, c := range cases {
		pre, dropped := capDiffLines(c.in, c.max)
		if pre != c.pre || dropped != c.dropped {
			t.Errorf("capDiffLines(%q, %d) = (%q, %d), want (%q, %d)",
				c.in, c.max, pre, dropped, c.pre, c.dropped)
		}
		// prefix must split into <= max lines.
		if n := len(splitLines(pre)); n > c.max {
			t.Errorf("prefix %q splits into %d lines, want <= %d", pre, n, c.max)
		}
	}
}

func TestEditDiffRedrawsWhenItsInputsChange(t *testing.T) {
	setDark(t, true)
	scheme := diffSchemes[defaultDiffScheme]
	scheme.dark.add.bg = lipgloss.Color("#010203")
	setSchemes(t, map[string]diffScheme{defaultDiffScheme: diffSchemes[defaultDiffScheme], "test-only": scheme})

	cases := []struct {
		name   string
		change func(t *testing.T, item *toolItem) (width int)
	}{
		{"width", func(*testing.T, *toolItem) int { return 40 }},
		{"edit", func(t *testing.T, item *toolItem) int {
			item.args = editArgs(t, "a := 1\nb := 2\n", "a := 3\nb := 2\n")
			return 100
		}},
		{"start line", func(_ *testing.T, item *toolItem) int { item.startLine = 900; return 100 }},
		{"background", func(t *testing.T, _ *toolItem) int { setDark(t, false); return 100 }},
		{"scheme", func(t *testing.T, _ *toolItem) int { setScheme(t, "test-only"); return 100 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := &toolItem{name: "EditFile", args: editArgs(t, "a := 1\nb := 2\n", "a := 10\nb := 2\n"), startLine: 10}
			before := item.render(100)
			width := tc.change(t, item)
			got := item.render(width)
			fresh := &toolItem{name: item.name, args: item.args, startLine: item.startLine}
			if want := fresh.render(width); !slices.Equal(got, want) {
				t.Errorf("after a %s change the block shows\n%s\nwant\n%s", tc.name, strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if slices.Equal(got, before) {
				t.Fatalf("a %s change leaves the block as it was, so this case checks nothing", tc.name)
			}
		})
	}
}
