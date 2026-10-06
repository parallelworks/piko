package permissions

import (
	"slices"
	"testing"
)

func TestSuggestBashRules(t *testing.T) {
	cases := []struct {
		command string
		want    []string
	}{
		{"go test ./...", []string{"Bash(go test *)"}},
		{"go version", []string{"Bash(go version *)"}},
		{"pnpm --version", []string{"Bash(pnpm *)"}},
		{"npm -v", []string{"Bash(npm *)"}},
		{"pnpm run lint", []string{"Bash(pnpm run lint *)"}},
		{"kubectl get pods -n x", []string{"Bash(kubectl get pods *)"}},
		{"git", []string{"Bash(git *)"}},
		{"git -C x add . && git commit -m x", []string{"Bash(git *)", "Bash(git commit *)"}},
		{"git add . && git commit -m x", []string{"Bash(git add *)", "Bash(git commit *)"}},
		{"git status && git status --short", []string{"Bash(git status *)"}},
		{"sed -i s/a/b/ f", []string{"Bash(sed *)"}},
		{"rm -rf build", []string{"Bash(rm *)"}},
		{"make", []string{"Bash(make *)"}},
		{"./scripts/deploy.sh --dry-run", []string{"Bash(./scripts/deploy.sh *)"}},
		{"cat a | jq .", []string{"Bash(cat a *)", "Bash(jq *)"}},
		{"curl -s https://example.com -o /dev/null", []string{"Bash(curl *)"}},
		{"ls *.go", []string{"Bash(ls *)"}},
		{"FOO=1 make", nil},
		{"bash -c x", nil},
		{"time go test", nil},
		{"awk '{print $1}' f", nil},
		{"echo $(x)", nil},
		{"diff <(a) <(b)", nil},
		{"(cd x && make)", nil},
		{"go test ./... 2>&1 | tail -20", nil},
		{"grep 'a|b' f", nil},
		{"echo hi\x1b[2J", nil},
		{"a; b; c; d; e; f", nil},
		{`git commit -m "handle a && cat b"`, nil},
		{"ls -la # tidy; cat the notes later", nil},
		{"cat > NOTES.md <<EOF\ngo run ./cmd/seed\nEOF", nil},
		{"find . -name x", nil},
		{"for f in a b; do cat $f; done", nil},
	}
	for _, c := range cases {
		if got := SuggestBashRules(c.command); !slices.Equal(got, c.want) {
			t.Errorf("SuggestBashRules(%q) = %v, want %v", c.command, got, c.want)
		}
	}
}

func TestCheckRulesForCommand(t *testing.T) {
	cases := []struct {
		rules   []string
		command string
		ok      bool
	}{
		{[]string{"Bash(go test *)"}, "go test ./...", true},
		{[]string{"Bash(go test:*)"}, "go test ./...", true},
		{[]string{"Bash(go test ./...)"}, "go test ./...", true},
		{[]string{"Bash(go *)"}, "go test ./...", true},
		{[]string{"Bash(go test *)", "Bash(git status *)"}, "go test ./... && git status", true},
		{[]string{"Bash(go test *)"}, "go test ./... && git status", false},
		{[]string{"Bash(go test *)", "Bash(curl *)"}, "go test ./...", false},
		{[]string{"Bash(go test *)", "Bash(go\u200b *)"}, "go test ./...", false},
		{[]string{"Bash(git status *)"}, "go test ./...", false},
		{[]string{"Bash"}, "go test ./...", false},
		{[]string{"Bash(bash *)"}, "bash -c x", false},
		{[]string{"Bash(go test *"}, "go test ./...", false},
		{nil, "go test ./...", false},
	}
	for _, c := range cases {
		if err := CheckRulesForCommand(c.rules, c.command); (err == nil) != c.ok {
			t.Errorf("CheckRulesForCommand(%v, %q) = %v, want ok=%v", c.rules, c.command, err, c.ok)
		}
	}
}

func TestRuleConfirmReason(t *testing.T) {
	cases := map[string]bool{
		ShellConfirmReason: true,
		"read-only mode: make is not a known read-only command":                   true,
		"plan mode: make is not a known read-only command":                        false,
		"read-only mode: make is not a known read-only command (workdir: /tmp/x)": false,
		"shell command (workdir: /tmp/x)":                                         false,
		"shell command with environment overrides":                                false,
		"recursive/force delete":                                                  false,
	}
	for reason, want := range cases {
		if got := RuleConfirmReason(reason); got != want {
			t.Errorf("RuleConfirmReason(%q) = %v, want %v", reason, got, want)
		}
	}
}
