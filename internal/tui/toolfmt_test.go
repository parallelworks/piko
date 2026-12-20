package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/parallelworks/piko/serverapi"
)

func TestSummarizeToolArgs(t *testing.T) {
	tests := []struct {
		name    string
		primary string
		in      string
		want    string
	}{
		{"grep priority order", "", `{"output_mode":"count","pattern":"admin"}`, `pattern: "admin", output_mode: "count"`},
		{"command", "", `{"command":"git status"}`, `command: "git status"`},
		{"omits content", "", `{"path":"a.txt","content":"a very long file body that should not appear"}`, `path: "a.txt"`},
		{"ask user question", "", `{"question":"Pick one","header":"Choice","multiSelect":true,"options":[{"label":"A","description":"first"}]}`, `question: "Pick one", header: "Choice", multiSelect: true`},
		{"empty", "", `{}`, ""},
		{"invalid json", "", `not json`, ""},

		// The headline argument reads bare.
		{"bare primary", "path", `{"path":"config.go"}`, "config.go"},
		{"bare primary keeps the rest", "path", `{"path":"agent.go","limit":20}`, `agent.go, limit: 20`},
		{"bare primary leads", "pattern", `{"path":"cmd","pattern":"handleFoo"}`, `handleFoo, path: "cmd"`},
		{"bare command", "command", `{"command":"ls -1"}`, "ls -1"},
		{"primary absent falls back", "path", `{"command":"ls -1"}`, `command: "ls -1"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := summarizeToolArgs(tt.primary, tt.in); got != tt.want {
				t.Errorf("summarizeToolArgs(%q, %s) = %q, want %q", tt.primary, tt.in, got, tt.want)
			}
		})
	}
}

func TestSanitizeNamesHiddenRunes(t *testing.T) {
	runes := func(rs ...rune) string { return string(rs) }
	joined := runes(0x1f469, 0x200d, 0x1f4bb, ' ', 0x645, 0x6cc, 0x200c, 0x62e, 0x648)
	tests := []struct {
		name, in, label, panel string
	}{
		{"a bidi control shows the order the command runs in", "rm -rf ./build/" + runes(0x202e) + "gnp.daolpu" + runes(0x202c), "rm -rf ./build/‹U+202E›gnp.daolpu‹U+202C›", "rm -rf ./build/‹U+202E›gnp.daolpu‹U+202C›"},
		{"an isolate keeps the panel's newline", "echo " + runes(0x2067) + "ok" + runes(0x2069) + "\nls", "echo ‹U+2067›ok‹U+2069› ls", "echo ‹U+2067›ok‹U+2069›\nls"},
		{"an invisible character never makes two commands look the same", "curl example" + runes(0x200b) + ".com", "curl example‹U+200B›.com", "curl example‹U+200B›.com"},
		{"tag characters can't carry text no one sees", "ls" + runes(0xe0041, 0xe0042), "ls‹U+E0041›‹U+E0042›", "ls‹U+E0041›‹U+E0042›"},
		{"a soft hyphen is named", "rm" + runes(0xad) + " -rf", "rm‹U+00AD› -rf", "rm‹U+00AD› -rf"},
		{"a grapheme joiner is named", "make" + runes(0x34f), "make‹U+034F›", "make‹U+034F›"},
		{"a variation selector past the tags can't carry text either", "ls" + runes(0xe0100), "ls‹U+E0100›", "ls‹U+E0100›"},
		{"a specials block character is named", "ls" + runes(0xfff0), "ls‹U+FFF0›", "ls‹U+FFF0›"},
		{"C1 controls are still dropped", "a" + runes(0x9b) + "31mb", "a31mb", "a31mb"},
		{"the joiners emoji and other scripts need stay", joined, joined, joined},
		{"a subdivision flag keeps its tags", "go \U0001F3F4\U000E0067\U000E0062\U000E0073\U000E0063\U000E0074\U000E007F", "go \U0001F3F4\U000E0067\U000E0062\U000E0073\U000E0063\U000E0074\U000E007F", "go \U0001F3F4\U000E0067\U000E0062\U000E0073\U000E0063\U000E0074\U000E007F"},
		{"a tag outside a flag is named", "go \U0001F3F4\U000E0067", "go \U0001F3F4‹U+E0067›", "go \U0001F3F4‹U+E0067›"},
		{"an ideographic variation selector stays after an ideograph", "葛\U000E0100城", "葛\U000E0100城", "葛\U000E0100城"},
		{"an ideographic variation selector after a Latin letter is named", "a\U000E0100", "a‹U+E0100›", "a‹U+E0100›"},
		{"a second variation selector after an ideograph is named", "葛\U000E0100\U000E0101", "葛\U000E0100‹U+E0101›", "葛\U000E0100‹U+E0101›"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sanitizeLabel(tt.in); got != tt.label {
				t.Errorf("sanitizeLabel(%q) = %q, want %q", tt.in, got, tt.label)
			}
			if got := sanitizePanelText(tt.in); got != tt.panel {
				t.Errorf("sanitizePanelText(%q) = %q, want %q", tt.in, got, tt.panel)
			}
		})
	}
}

// The bare form has no %q to neutralise control characters, so it must sanitize.
func TestSummarizeToolArgsBareSanitizes(t *testing.T) {
	// \u001b keeps the JSON valid; the decoded value carries a real escape.
	got := summarizeToolArgs("path", `{"path":"a\u001b[31mred\nnext.go"}`)
	if strings.ContainsAny(got, "\x1b\n") {
		t.Errorf("bare argument leaked a control character: %q", got)
	}
	if !strings.Contains(got, "red") || !strings.Contains(got, "next.go") {
		t.Errorf("sanitizing should strip the escape, not the text: %q", got)
	}
}

// %v prints the strings inside an array or object verbatim, so a non-string
// argument needs the same sanitizing a string one gets.
func TestSummarizeToolArgsSanitizesNonStringArgs(t *testing.T) {
	for _, in := range []string{
		`{"path":["a\u001b[31mred"]}`,
		`{"path":{"k":"v\u001b[2J"}}`,
		`{"command":"ls","extra":["x\u001b[2J"]}`,
	} {
		if got := summarizeToolArgs("path", in); strings.ContainsRune(got, 0x1b) {
			t.Errorf("summarizeToolArgs(%s) leaked an escape: %q", in, got)
		}
	}
}

func TestSummarizeToolArgsHyperlinkURL(t *testing.T) {
	longURL := "https://example.com/very/long/path/segment/that/exceeds/the/fifty/rune/display/budget?q=1"
	got := summarizeToolArgs("", `{"url":`+`"`+longURL+`"}`)

	if !strings.Contains(got, ansi.SetHyperlink(longURL)) {
		t.Errorf("expected OSC 8 hyperlink targeting full URL, got %q", got)
	}
	if !strings.Contains(got, ansi.ResetHyperlink()) {
		t.Errorf("expected OSC 8 reset closing the hyperlink, got %q", got)
	}
	// Visible text (escape codes stripped) must still be truncated.
	if visible := ansi.Strip(got); !strings.Contains(visible, "...") {
		t.Errorf("expected truncated visible text, got %q", visible)
	}
}

// An expanded block shows the call as it was made: nothing clipped, and the
// command's own lines intact.
func TestFullToolArgs(t *testing.T) {
	long := strings.Repeat("go test ./cmd/cli/... && ", 6) + "echo done"
	tests := []struct {
		name    string
		primary string
		in      string
		want    string
	}{
		{"keeps a long value whole", "command", `{"command":"` + long + `"}`, long},
		{"keeps the value's own lines", "command", `{"command":"one\ntwo\nthree"}`, "one\ntwo\nthree"},
		{"drops a trailing newline", "command", `{"command":"one\ntwo\n"}`, "one\ntwo"},
		{"a multi-line call puts the rest on their own rows", "command",
			`{"command":"one\ntwo","timeout":30}`, "one\ntwo\ntimeout: 30"},
		{"a one-line call still reads inline", "command",
			`{"command":"ls -1","timeout":30}`, "ls -1, timeout: 30"},
		{"still omits content", "path", `{"path":"a.txt","content":"a very long file body"}`, "a.txt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fullToolArgs(tt.primary, tt.in); got != tt.want {
				t.Errorf("fullToolArgs(%q, %s) = %q, want %q", tt.primary, tt.in, got, tt.want)
			}
		})
	}
}

// Keeping the newlines must not keep the escapes: a command is model-authored,
// and the compact form's %q is not there to neutralise them.
func TestFullToolArgsSanitizes(t *testing.T) {
	for _, in := range []string{
		`{"command":"echo one\n\u001b[2Jecho two"}`,
		`{"command":"ls","note":"a\u001b[31mb"}`,
		`{"command":"ls","extra":["x\u001b[2J"]}`,
	} {
		got := fullToolArgs("command", in)
		if strings.ContainsRune(got, 0x1b) {
			t.Errorf("fullToolArgs(%s) leaked an escape: %q", in, got)
		}
	}
}

// Keeping the newlines must not keep the quotes open either: a value that closes
// its own would read as further arguments the call never carried.
func TestFullToolArgsQuotesValues(t *testing.T) {
	got := fullToolArgs("command", `{"command":"ls","note":"a\" , faked: \"b"}`)
	if want := `ls, note: "a\" , faked: \"b"`; got != want {
		t.Errorf("fullToolArgs = %q, want %q", got, want)
	}
}

// The compact form truncates the visible URL, so only the full form can carry
// text and link that agree.
func TestFullToolArgsHyperlinkURL(t *testing.T) {
	longURL := "https://example.com/very/long/path/segment/that/exceeds/the/fifty/rune/display/budget?q=1"
	got := fullToolArgs("", `{"url":"`+longURL+`"}`)

	if !strings.Contains(got, ansi.SetHyperlink(longURL)) {
		t.Errorf("expected OSC 8 hyperlink targeting full URL, got %q", got)
	}
	if visible := ansi.Strip(got); !strings.Contains(visible, longURL) {
		t.Errorf("expected the whole URL visible, got %q", visible)
	}
}

func TestSummarizeToolResult(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"single line", "Found 3 files", "Found 3 files"},
		{"multi line", "line one\nline two\nline three", "line one  (+2 lines)"},
		{"empty", "", "(no output)"},
		{"whitespace only", "   \n  ", "(no output)"},
		{"trailing newline", "only line\n", "only line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := summarizeToolResult(tt.in); got != tt.want {
				t.Errorf("summarizeToolResult(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestToolSummary(t *testing.T) {
	numbered := func(n int) string {
		var b strings.Builder
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&b, "%6d\tline %d\n", i, i)
		}
		return b.String()
	}
	tests := []struct {
		name    string
		tool    string
		args    string
		result  string
		isError bool
		want    string
	}{
		{"read one line", "ReadFile", `{"file_path":"a.go"}`, numbered(1), false, "Read 1 line"},
		{"read many lines", "ReadFile", `{"file_path":"a.go"}`, numbered(213), false, "Read 213 lines"},
		{"read truncated", "ReadFile", `{}`, numbered(2000) + "... (truncated, 312 more lines)\n", false, "Read 2000 lines (312 more)"},
		{"read empty file", "ReadFile", `{}`, "(empty file)", false, "Empty file"},
		{"read image", "ReadFile", `{}`, "Read image logo.png (attached below).", false, "Read image"},
		{"read binary", "ReadFile", `{}`, "Error: a.bin appears to be a binary file", false, "Error: a.bin appears to be a binary file"},

		{"grep files by default", "GrepSearch", `{"pattern":"x"}`, "a.go\nb.go\nc.go", false, "Found 3 files"},
		{"grep one file", "GrepSearch", `{"pattern":"x","output_mode":"files_with_matches"}`, "a.go", false, "Found 1 file"},
		{"grep no matches", "GrepSearch", `{"pattern":"x"}`, "No matches found.", false, "No matches"},
		{"grep offset past end", "GrepSearch", `{"pattern":"x"}`, "No results after applying offset.", false, "No matches"},
		{"grep content mode", "GrepSearch", `{"pattern":"x","output_mode":"content"}`, "a.go:1:hit\na.go:9:hit\nb.go:4:hit", false, "Found 3 matches in 2 files"},
		{"grep content with colons in text", "GrepSearch", `{"output_mode":"content"}`, "a.go:1:url := \"http://x\"", false, "Found 1 match in 1 file"},
		{"grep count mode", "GrepSearch", `{"pattern":"x","output_mode":"count"}`, "a.go:7\nb.go:2", false, "Found 9 matches in 2 files"},
		{"grep truncated", "GrepSearch", `{"pattern":"x"}`, "a.go\nb.go\n... (showing 250 of more results)", false, "Found 2 files (truncated)"},
		{"grep error", "GrepSearch", `{"pattern":"["}`, "ripgrep error (exit 2): regex parse error", true, "ripgrep error (exit 2): regex parse error"},
		// ripgrep reports its own failures with a nil error, so isError is false.
		{"grep error in band", "GrepSearch", `{"pattern":"["}`, "ripgrep error (exit 2): regex parse error", false, "ripgrep error (exit 2): regex parse error"},
		{"grep content skips context rows", "GrepSearch", `{"output_mode":"content","C":1}`, "a.go-1-before\na.go:2:hit\na.go-3-after\n--\nb.go:9:hit", false, "Found 2 matches in 2 files"},
		{"grep content without line numbers", "GrepSearch", `{"output_mode":"content","n":false}`, "a.go:hit\na.go:hit\nb.go:hit", false, "Found 3 matches in 2 files"},
		{"grep count of one file has no path", "GrepSearch", `{"output_mode":"count","path":"a.go"}`, "41", false, "Found 41 matches in 1 file"},
		{"grep files with their header", "GrepSearch", `{"pattern":"x"}`, "Found 3 files\na.go\nb.go\nc.go", false, "Found 3 files"},
		{"grep one file with its header", "GrepSearch", `{"pattern":"x"}`, "Found 1 file\na.go", false, "Found 1 file"},
		{"grep files paged", "GrepSearch", `{"pattern":"x"}`, "Found 2 files limit: 2\na.go\nb.go", false, "Found 2 files (truncated)"},
		{"grep files past an offset only", "GrepSearch", `{"pattern":"x"}`, "Found 2 files offset: 5\na.go\nb.go", false, "Found 2 files"},
		{"grep no files", "GrepSearch", `{"pattern":"x"}`, "No files found", false, "No matches"},
		{"grep no content matches", "GrepSearch", `{"output_mode":"content"}`, "No matches found", false, "No matches"},
		{"grep files past the last", "GrepSearch", `{"pattern":"x"}`, "No entries at this offset. [Showing results with pagination = offset: 9]", false, "No matches"},
		{"grep count with its totals", "GrepSearch", `{"output_mode":"count"}`, "a.go:7\nb.go:2\n\nFound 9 total occurrences across 2 files.", false, "Found 9 matches in 2 files"},
		{"grep count paged", "GrepSearch", `{"output_mode":"count"}`, "a.go:7\n\nFound 9 total occurrences across 2 files. with pagination = limit: 1", false, "Found 9 matches in 2 files (truncated)"},
		{"grep count of one file", "GrepSearch", `{"output_mode":"count","path":"a.go"}`, "a.go:41\n\nFound 41 total occurrences across 1 file.", false, "Found 41 matches in 1 file"},
		{"grep count with none", "GrepSearch", `{"output_mode":"count"}`, "No matches found\n\nFound 0 total occurrences across 0 files.", false, "No matches"},
		{"grep content paged", "GrepSearch", `{"output_mode":"content"}`, "a.go:1:hit\nb.go:4:hit\n\n[Showing results with pagination = limit: 2]", false, "Found 2 matches in 2 files (truncated)"},
		{"grep content past an offset with none", "GrepSearch", `{"output_mode":"content"}`, "No matches found\n\n[Showing results with pagination = offset: 5]", false, "No matches"},
		{"grep content of one file", "GrepSearch", `{"output_mode":"content","path":"a.go","C":1}`, "1-before\n2:hit\n3-after\n--\n9:hit", false, "Found 2 matches in 1 file"},
		{"grep content of one binary file", "GrepSearch", `{"output_mode":"content","path":"a.bin"}`, "1:hit\n4:hit\nbinary file matches (found \"\\0\" byte around offset 15)", false, "Found 2 matches in 1 file"},
		{"grep files with a deny rule's note", "GrepSearch", `{"pattern":"x"}`, "No files found\n(Files these deny rules cover are left out: ReadFile(.env))", false, "No matches"},

		{"glob files", "GlobSearch", `{"pattern":"**/*.go"}`, "a.go\nb.go", false, "Found 2 files"},
		{"glob none", "GlobSearch", `{"pattern":"**/*.rs"}`, "No files matched the pattern.", false, "No files matched"},
		{"glob truncated", "GlobSearch", `{}`, "a.go\n... (truncated at 100 most recently modified results; narrow the pattern)", false, "Found 1 file (truncated)"},

		{"bash first line", "Bash", `{"command":"ls"}`, "a.go\nb.go\nc.go", false, "a.go  (+2 lines)"},
		{"bash no output", "Bash", `{"command":"true"}`, "(no output)", false, "(no output)"},
		{"bash failure", "Bash", `{"command":"false"}`, "oops\nbad\nExit code: 1", false, "Exit 1 · 2 lines"},
		// tools_bash.go separates the footer with a blank line, which is not output.
		{"bash failure after a trailing newline", "Bash", `{"command":"false"}`, "hello\n\nExit code: 1", false, "Exit 1 · 1 line"},
		{"bash failure with no output", "Bash", `{"command":"false"}`, "Exit code: 127", false, "Exit 127"},

		{"webfetch", "WebFetch", `{"url":"https://x"}`, "HTTP 200\n\nline\nline\nline", false, "HTTP 200 · 3 lines"},
		{"webfetch failure has no body", "WebFetch", `{"url":"https://x"}`, "HTTP 404: not found", false, "HTTP 404: not found"},

		{"edit falls through", "EditFile", `{}`, "Edited a.go: replaced 1 occurrence(s)", false, "Edited a.go: replaced 1 occurrence(s)"},

		{"read nobody could approve", "ReadFile", `{"path":"/etc/hosts"}`, serverapi.UnattendedToolUse("ReadFile /etc/hosts (file is outside the workspace)"), false, "Denied: this session cannot ask for approval"},
		{"edit nobody could approve", "EditFile", `{"path":"/etc/hosts","old_string":"a","new_string":"b"}`, serverapi.UnattendedToolUse("EditFile /etc/hosts (file is outside the workspace)"), false, "Denied: this session cannot ask for approval"},
		{"mcp falls through", "mcp__linear__list_issues", `{}`, "one\ntwo", false, "one  (+1 lines)"},
		{"unknown falls through", "TotallyUnknown", `{}`, "hello", false, "hello"},
		{"error short-circuits counting", "ReadFile", `{}`, "permission denied", true, "permission denied"},
		{"empty result", "GrepSearch", `{}`, "   \n", false, "(no output)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := toolSummary(tt.tool, tt.args, tt.result, tt.isError); got != tt.want {
				t.Errorf("toolSummary(%s) = %q, want %q", tt.tool, got, tt.want)
			}
		})
	}
}

// A result the registry spilled to disk still reports the lines it did read,
// flagged so the count is not mistaken for the whole file.
func TestToolSummaryOversizedResult(t *testing.T) {
	body := "     1\tone\n     2\ttwo\n" + toolOutputTruncationMarker + "50KB ...\n\nFull output saved to: /tmp/tool-1.txt"
	if got := toolSummary("ReadFile", `{}`, body, false); got != "Read 2 lines (output truncated)" {
		t.Errorf("summary = %q", got)
	}
}

func TestRollupSentence(t *testing.T) {
	tests := []struct {
		name  string
		names []string
		want  string
	}{
		{"empty", nil, ""},
		{"one read", []string{"ReadFile"}, "Read 1 file"},
		{"two reads", []string{"ReadFile", "ReadFile"}, "Read 2 files"},
		{"grep and glob share a clause", []string{"GrepSearch", "GlobSearch"}, "Searched for 2 patterns"},
		{"fixed clause order regardless of call order", []string{"Bash", "ReadFile", "GrepSearch"}, "Searched for 1 pattern, read 1 file, ran 1 shell command"},
		{"the ticket's sentence", []string{
			"GrepSearch", "GrepSearch", "GrepSearch", "GrepSearch", "GrepSearch", "GrepSearch", "GrepSearch",
			"ReadFile", "ReadFile", "ReadFile", "ReadFile", "ReadFile", "ReadFile",
			"Bash", "Bash", "Bash", "Bash", "Bash",
		}, "Searched for 7 patterns, read 6 files, ran 5 shell commands"},
		{"mcp and unknown", []string{"mcp__linear__get_issue", "Frobnicate"}, "Called linear 1 time, ran 1 tool"},
		{"mcp servers in first-call order", []string{"mcp__linear__get_issue", "ReadFile", "mcp__github__get_file", "mcp__linear__list_issues"}, "Read 1 file, called linear 2 times, called github 1 time"},
		{"webfetch and skill", []string{"WebFetch", "Skill", "SendMessage"}, "Fetched 1 URL, loaded 1 skill, sent 1 message"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rollupSentence(tt.names, false); got != tt.want {
				t.Errorf("rollupSentence(%v) = %q, want %q", tt.names, got, tt.want)
			}
		})
	}
}

func TestRollupSentenceRunning(t *testing.T) {
	tests := []struct {
		names []string
		want  string
	}{
		{nil, ""},
		{[]string{"Bash", "ReadFile", "GrepSearch"}, "Searching for 1 pattern, reading 1 file, running 1 shell command…"},
		{[]string{"WebFetch", "Skill", "SendMessage"}, "Fetching 1 URL, loading 1 skill, sending 1 message…"},
		{[]string{"mcp__linear__get_issue", "Frobnicate"}, "Calling linear 1 time, running 1 tool…"},
	}
	for _, tt := range tests {
		if got := rollupSentence(tt.names, true); got != tt.want {
			t.Errorf("rollupSentence(%v, true) = %q, want %q", tt.names, got, tt.want)
		}
	}
}
