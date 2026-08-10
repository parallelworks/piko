package hooks

import "testing"

func TestMatcher(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		value   string
		want    bool
	}{
		{"empty matches all", "", "Bash", true},
		{"star matches all", "*", "anything", true},
		{"exact match", "Bash", "Bash", true},
		{"exact is case-sensitive", "bash", "Bash", false},
		{"exact no substring", "Bash", "BashTool", false},
		{"pipe list hit", "Edit|Write", "Write", true},
		{"pipe list miss", "Edit|Write", "Bash", false},
		{"comma list hit", "Edit,Write", "Edit", true},
		{"comma list with spaces", "Edit, Write", "Write", true},
		{"mcp exact", "mcp__github__get_issue", "mcp__github__get_issue", true},
		{"regex prefix", "Notebook.*", "NotebookEdit", true},
		{"bare word is exact not substring", "book", "NotebookEdit", false},
		{"regex unanchored", "book.", "NotebookEdit", true},
		{"regex mcp wildcard", "mcp__.*__write.*", "mcp__fs__write_file", true},
		{"regex mcp wildcard miss", "mcp__.*__write.*", "mcp__fs__read_file", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := compileMatcher(tc.pattern)
			if err != nil {
				t.Fatalf("compileMatcher(%q): %v", tc.pattern, err)
			}
			if got := m.matches(tc.value); got != tc.want {
				t.Errorf("matcher %q on %q = %v, want %v", tc.pattern, tc.value, got, tc.want)
			}
		})
	}
}

func TestMatcherInvalidRegexNeverMatches(t *testing.T) {
	m, err := compileMatcher("([unclosed")
	if err == nil {
		t.Fatal("expected compile error")
	}
	if m.matches("anything") {
		t.Error("invalid regex must never match")
	}
}

func TestMatcherDashedNamesMatchExactly(t *testing.T) {
	m, err := compileMatcher("code-reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if !m.matches("code-reviewer") {
		t.Error("exact dashed name must match")
	}
	if m.matches("my-code-reviewer-2") {
		t.Error("dashed name must not substring-match")
	}
	m, err = compileMatcher("code-reviewer,fact-checker")
	if err != nil {
		t.Fatal(err)
	}
	if !m.matches("fact-checker") || m.matches("fact-checker-2") {
		t.Error("dashed list entries must match exactly")
	}
}
