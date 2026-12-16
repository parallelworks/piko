package permissions

import (
	"encoding/json"
	"strings"
	"testing"
)

func askRules(raw ...string) *Asklist {
	rules := make([]Rule, len(raw))
	for i, r := range raw {
		rules[i] = Rule{Raw: r, Source: SourceUser, Kind: KindAsk}
	}
	return NewAsklist(rules)
}

// An ask rule reads a call as a deny rule does, so wrapping or chaining a command doesn't get past it.
func TestAsksMatchesWhatADenyRuleWould(t *testing.T) {
	a := askRules("Bash(git push *)", "WebFetch(domain:example.com)", "Task(Explore)", "mcp__github")
	for _, c := range []struct {
		tool, args string
		want       bool
	}{
		{"Bash", string(bashArgs("git push origin main")), true},
		{"Bash", string(bashArgs("cd repo && git push origin")), true},
		{"Bash", string(bashArgs("sudo git push origin")), true},
		{"Bash", string(bashArgs(`bash -c "git push origin"`)), true},
		{"Bash", string(bashArgs("echo $(git push origin)")), true},
		{"Bash", string(bashArgs("git status")), false},
		{"WebFetch", `{"url":"https://EXAMPLE.com/a"}`, true},
		{"WebFetch", `{"url":"https://example.org"}`, false},
		{"Task", `{"subagent_type":"Explore"}`, true},
		{"Task", `{"subagent_type":"Plan"}`, false},
		{"mcp__github__create_issue", `{}`, true},
		{"ReadFile", `{"path":"x"}`, false},
	} {
		if _, got := a.Asks(c.tool, json.RawMessage(c.args)); got != c.want {
			t.Errorf("Asks(%s, %s) = %v, want %v", c.tool, c.args, got, c.want)
		}
	}
}

func TestAsksReasonNamesTheRule(t *testing.T) {
	a := askRules("WebFetch", "Bash(git push *)")
	for _, c := range []struct {
		tool string
		args json.RawMessage
		want string
	}{
		{"WebFetch", json.RawMessage(`{"url":"https://example.com"}`), "rule WebFetch says to ask"},
		{"Bash", bashArgs("git push"), "rule Bash(git push *) says to ask"},
	} {
		if reason, ok := a.Asks(c.tool, c.args); !ok || reason != c.want {
			t.Errorf("Asks(%s) = %q, %v; want %q", c.tool, reason, ok, c.want)
		}
	}
}

// A command too long to read in full can't be cleared of an ask rule, so it asks.
func TestAsksWhatItCannotReadInFull(t *testing.T) {
	command := strings.Repeat("eval true; ", maxCommandSources) + `bash -c "bash -c 'git push'"`
	if reason, ok := askRules("Bash(git push *)").Asks("Bash", bashArgs(command)); !ok || reason != "command is too long to check against the ask rules" {
		t.Errorf("Asks = %q, %v", reason, ok)
	}
}

func TestShadows(t *testing.T) {
	a := askRules("Bash", "mcp__github", "WebFetch(domain:example.com)")
	for allow, want := range map[string]string{"Bash(ls *)": "Bash", "mcp__github__create_issue": "mcp__github", "WebFetch": "", "broken(": ""} {
		r, ok := a.Shadows(allow)
		if ok != (want != "") || r.Raw != want {
			t.Errorf("Shadows(%q) = %q, %v; want %q", allow, r.Raw, ok, want)
		}
	}
}
