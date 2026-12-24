package skilldef

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveTemplate(t *testing.T) {
	// wantFull is true only when an unescaped $ARGUMENTS/$ARGS expanded: indexed
	// and named placeholders leave the fallback on so extra text is never dropped.
	tests := []struct {
		name       string
		body, args string
		argNames   []string
		want       string
		wantFull   bool
	}{
		// $N is 0-based: $0 is the first argument, matching $ARGUMENTS[N].
		{"positional-and-full", "Review $ARGUMENTS focusing on $0 and $1.", "bugs perf", nil, "Review bugs perf focusing on bugs and perf.", true},
		// A missing indexed argument leaves the placeholder literal.
		{"empty-args", "only $0 set", "", nil, "only $0 set", false},
		// $N inside a larger number is prose, not a placeholder.
		{"prose-number", "The budget is $100 for this task.", "prod", nil, "The budget is $100 for this task.", false},
		{"out-of-range", "Costs $5, see $1.", "a b", nil, "Costs $5, see b.", false},
		{"adjacent", "adjacent $0$1 pair", "a b", nil, "adjacent ab pair", false},
		{"trailing", "ends with $2", "a b c", nil, "ends with c", false},
		{"none", "no placeholders", "args", nil, "no placeholders", false},
		// Explicit indexed form.
		{"indexed", "first=$ARGUMENTS[0] third=$ARGUMENTS[2]", "a b c", nil, "first=a third=c", false},
		{"indexed-oob", "x=$ARGUMENTS[9]", "a b", nil, "x=$ARGUMENTS[9]", false},
		// An index too large for int is out of range, so it stays literal too.
		{"indexed-overflow", "x=$ARGUMENTS[99999999999999999999]", "a b", nil, "x=$ARGUMENTS[99999999999999999999]", false},
		// Unclosed or non-numeric brackets fall back to a bare $ARGUMENTS match.
		{"indexed-unclosed", "x=$ARGUMENTS[0", "a b", nil, "x=a b[0", true},
		{"indexed-non-numeric", "x=$ARGUMENTS[foo]", "a b", nil, "x=a b[foo]", true},
		// Shell-style quoting: a quoted value is a single argument.
		{"quoted", "component=$0 from=$1", `"search bar" React`, nil, "component=search bar from=React", false},
		{"escaped-space", "component=$0 from=$1", `search\ bar React`, nil, "component=search bar from=React", false},
		{"escaped-quote", "component=$0 from=$1", `"say \"hello\"" React`, nil, `component=say "hello" from=React`, false},
		{"single-quoted", "component=$0 from=$1", `'search bar' React`, nil, "component=search bar from=React", false},
		{"empty-quoted", "first=[$0] second=[$1]", `"" value`, nil, "first=[] second=[value]", false},
		{"unicode", "first=$0 second=$1", `café "snow ☃"`, nil, "first=café second=snow ☃", false},
		{"path-flags-punctuation", "path=$0 flag=$1 note=$2", `./dir/file.go --fix "why?! #42"`, nil, "path=./dir/file.go flag=--fix note=why?! #42", false},
		{"multiline", "first=$0 second=$1 raw=$ARGS", "first\nsecond", nil, "first=first second=second raw=first\nsecond", true},
		// Named arguments map to positions in argNames order.
		{"named", "Migrate $comp from $src", "SearchBar React", []string{"comp", "src"}, "Migrate SearchBar from React", false},
		// A declared name with no matching argument expands to empty; only
		// undeclared names stay literal.
		{"named-missing", "Migrate $comp from $src", "SearchBar", []string{"comp", "src"}, "Migrate SearchBar from ", false},
		{"named-undeclared", "keep $unknown literal", "a b", []string{"comp"}, "keep $unknown literal", false},
		// $ARGUMENTS is the raw string; indexed reads the split fields.
		{"full-is-verbatim", "raw=$ARGUMENTS idx=$0", `"a b" c`, nil, `raw="a b" c idx=a b`, true},
		// Escaping: a single backslash makes a placeholder literal and is
		// dropped. An escaped placeholder never injected the args, so the
		// ARGUMENTS: fallback still fires.
		{"escaped-digit", `price is \$1.00`, "x y", nil, "price is $1.00", false},
		{"escaped-arguments", `literal \$ARGUMENTS here`, "x", nil, "literal $ARGUMENTS here", false},
		{"escaped-named", `keep \$comp`, "x", []string{"comp"}, "keep $comp", false},
		// A backslash before a non-placeholder $ is left unchanged.
		{"backslash-before-nonplaceholder", `path \$HOME/bin`, "x", nil, `path \$HOME/bin`, false},
		// Doubled backslash keeps both and the placeholder still expands.
		{"doubled-backslash-expands", `esc \\$ARGS done`, "arg", nil, `esc \\arg done`, true},
		// An escaped placeholder alongside a real one: only the unescaped expands.
		{"mixed-escaped-and-real", `\$ARGS vs $ARGS`, "hit", nil, "$ARGS vs hit", true},
		{"doubled-backslash-indexed", `esc \\$0 done`, "arg", nil, `esc \\arg done`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, full := ResolveTemplate(tt.body, tt.args, tt.argNames)
			if got != tt.want || full != tt.wantFull {
				t.Errorf("ResolveTemplate(%q, %q, %v) = (%q, %v), want (%q, %v)",
					tt.body, tt.args, tt.argNames, got, full, tt.want, tt.wantFull)
			}
		})
	}
}

func TestParseArgsRejectsMalformedQuoting(t *testing.T) {
	for _, args := range []string{`"unterminated`, `'unterminated`, `trailing\`} {
		if _, err := parseArgs(args); err == nil {
			t.Errorf("parseArgs(%q) succeeded, want an error", args)
		}
	}
}

func TestValidateTemplateArgs(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		names      []string
		structured bool
	}{
		{name: "implicit append", body: "Review the request."},
		{name: "raw arguments", body: "Review $ARGUMENTS"},
		{name: "raw args", body: "Review $ARGS"},
		{name: "prose number", body: "Budget is $100."},
		{name: "undeclared name", body: "Read $HOME."},
		{name: "unused named argument", body: "Review $ARGS", names: []string{"target"}},
		{name: "escaped positional", body: `Price is \$1.`},
		{name: "escaped indexed", body: `Literal \$ARGUMENTS[0].`},
		{name: "escaped named", body: `Literal \$target.`, names: []string{"target"}},
		{name: "odd backslashes", body: `Literal \\\$0.`},
		{name: "raw after escaped positional", body: `Literal \$0, review $ARGS`},
		{name: "malformed index", body: "Review $ARGUMENTS[foo]"},
		{name: "unclosed index", body: "Review $ARGUMENTS[0"},
		{name: "raw beside a shell command", body: "!`git status`\n\nReview $ARGUMENTS"},
		{name: "raw beside a shell block", body: "```!\ngit status\n```\n\nReview $ARGS"},
		{name: "escaped raw in a shell command", body: `!` + "`" + `echo \$ARGS` + "`"},
		{name: "raw in an unclosed shell block", body: "```!\necho $ARGS"},
		{name: "positional", body: "Review $0", structured: true},
		{name: "indexed", body: "Review $ARGUMENTS[0]", structured: true},
		{name: "named", body: "Review $target", names: []string{"target"}, structured: true},
		{name: "even backslashes", body: `Review \\$0`, structured: true},
		{name: "raw and positional", body: "Review $ARGS and $0", structured: true},
		{name: "escaped and positional", body: `Literal \$0, review $1`, structured: true},
		{name: "raw in a shell command", body: "Log: !`git log --grep=\"$ARGUMENTS\"`", structured: true},
		{name: "raw in a shell block", body: "```!\ngit add -A\ngit commit -m \"$ARGS\"\n```", structured: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, args := range []string{"I'm on the agents pages", `an unmatched "`, "first line\nsecond isn't quoted", `ends with\`} {
				err := ValidateTemplateArgs(tt.body, args, tt.names)
				if tt.structured {
					require.Error(t, err, "args: %q", args)
				} else {
					require.NoError(t, err, "args: %q", args)
				}
			}
			require.NoError(t, ValidateTemplateArgs(tt.body, `"search bar" React`, tt.names))
		})
	}
}

func TestValidateTemplateArgsRunsNoShellCommand(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	for _, body := range []string{
		"!`touch " + ran + " $ARGS`",
		"```!\ntouch " + ran + " $ARGS\n```",
	} {
		require.Error(t, ValidateTemplateArgs(body, "I'm here", nil))
		require.NoError(t, ValidateTemplateArgs(body, "fine", nil))
	}
	require.NoFileExists(t, ran)
}
