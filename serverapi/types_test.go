package serverapi

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestGrantRootNarrowsHomeAndRoots(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	sep := string(filepath.Separator)
	cases := []struct {
		target, root string
		subtree      bool
	}{
		{filepath.Join(home, "proj", "sub", "f.txt"), filepath.Join(home, "proj", "sub"), true},
		{filepath.Join(home, "proj") + sep, filepath.Join(home, "proj"), true},
		{home + sep, home, false},
		{filepath.Dir(home) + sep, filepath.Dir(home), false},
		{sep, sep, false},
		{filepath.Join(home, ".gitconfig"), filepath.Join(home, ".gitconfig"), false},
		{filepath.Join(filepath.Dir(home), "sibling.txt"), filepath.Join(filepath.Dir(home), "sibling.txt"), false},
		{sep + "etc", sep + "etc", false},
	}
	for _, c := range cases {
		root, subtree := GrantRoot(c.target)
		if root != c.root || subtree != c.subtree {
			t.Errorf("GrantRoot(%q) = %q, %v; want %q, %v", c.target, root, subtree, c.root, c.subtree)
		}
	}
}

// The model reads a declined call as the user's answer rather than an error.
func TestRejectedToolUseWording(t *testing.T) {
	const (
		rejected = "The user declined this tool call, so it did not run (if it was a file edit, the file is unchanged: new_string is NOT in it)."
		denied   = "Permission to make this tool call was refused, so it did not run (if it was a file edit, the file is unchanged: new_string is NOT in it)."
	)
	cases := []struct {
		name     string
		build    func(string) string
		feedback string
		want     string
	}{
		{"main with feedback", RejectedToolUse, "keep the build dir", rejected + " To tell you how to proceed, the user said:\nkeep the build dir"},
		{"main without feedback", RejectedToolUse, "", rejected + " STOP the current work and wait until the user says what to do next."},
		{"main with blank feedback", RejectedToolUse, "  \n", rejected + " STOP the current work and wait until the user says what to do next."},
		{"subagent with feedback", SubagentRejectedToolUse, "use the staging bucket", denied + " The user said:\nuse the staging bucket"},
		{"subagent without feedback", SubagentRejectedToolUse, "", denied + " Finish your task another way, or say in your report what this blocked."},
		{"subagent with blank feedback", SubagentRejectedToolUse, "  \n", denied + " Finish your task another way, or say in your report what this blocked."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.build(c.feedback)
			if got != c.want {
				t.Errorf("result = %q, want %q", got, c.want)
			}
			if feedback, ok := ParseRejectedToolUse(got); !ok || feedback != strings.TrimSpace(c.feedback) {
				t.Errorf("ParseRejectedToolUse(%q) = %q, %v", got, feedback, ok)
			}
		})
	}
	if _, ok := ParseRejectedToolUse("Error: user denied command execution"); ok {
		t.Error("an error read as the user's rejection")
	}
	for result, want := range map[string]string{
		legacyRejectedToolUse + " … To tell you how to proceed, the user said:\nkeep the build dir": "keep the build dir",
		legacySubagentRejectedToolUse + " … The user said:\nuse the staging bucket":                 "use the staging bucket",
		legacyRejectedToolUse + " … STOP":                                                           "",
	} {
		if feedback, ok := ParseRejectedToolUse(result); !ok || feedback != want {
			t.Errorf("ParseRejectedToolUse(%q) = %q, %v; want %q from a session saved before this wording", result, feedback, ok, want)
		}
	}
}

func TestUnattendedToolUseWording(t *testing.T) {
	const want = "Permission was refused automatically: this call needs approval, and nobody in this session can answer a permission prompt. Nothing was done, so do not report it as done and do not try it again; this action, and anything else that needs approval, will be refused the same way until the session ends. Let the user know what was blocked and why you wanted it, then go on with the parts of the task that need no approval. Needed approval for: rm -rf build (shell command)"
	got := UnattendedToolUse("rm -rf build (shell command)")
	if got != want {
		t.Errorf("result = %q, want %q", got, want)
	}
	if !IsUnattendedToolUse(got) {
		t.Error("the automatic denial isn't recognized")
	}
	if _, ok := ParseRejectedToolUse(got); ok {
		t.Error("the automatic denial read as the user's rejection")
	}
	if IsUnattendedToolUse(SubagentRejectedToolUse("")) {
		t.Error("a subagent's rejection read as an automatic denial")
	}
	old := legacyUnattendedToolUse + " … rm -rf build (shell command)"
	if !IsUnattendedToolUse(old) {
		t.Error("an automatic denial saved before this wording isn't recognized")
	}
	if _, ok := ParseRejectedToolUse(old); ok {
		t.Error("an automatic denial saved before this wording read as the user's rejection")
	}
}

func TestWaitsOnAnswerOnlyForQuestions(t *testing.T) {
	ask := ApprovalRequest{Kind: ApprovalKindAsk}
	for _, tt := range []struct {
		name    string
		pending []ApprovalRequest
		want    bool
	}{
		{name: "nothing pending", want: false},
		{name: "one question", pending: []ApprovalRequest{ask}, want: true},
		{name: "two questions", pending: []ApprovalRequest{ask, ask}, want: true},
		{name: "a command", pending: []ApprovalRequest{{Kind: ApprovalKindConfirm}}, want: false},
		{name: "a plan", pending: []ApprovalRequest{{Kind: ApprovalKindPlan}}, want: false},
		{name: "a question and a command", pending: []ApprovalRequest{ask, {Kind: ApprovalKindConfirm}}, want: false},
	} {
		if got := WaitsOnAnswer(tt.pending); got != tt.want {
			t.Errorf("%s: WaitsOnAnswer = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestStatusHasBackend(t *testing.T) {
	for _, tt := range []struct {
		status string
		want   map[string]bool
	}{
		{status: `{"claudeAccounts":true,"backends":["native","claude-code"]}`, want: map[string]bool{"native": true, "claude-code": true, "codex": false}},
		{status: `{"claudeAccounts":true,"backends":["native"]}`, want: map[string]bool{"native": true, "claude-code": false, "codex": false}},
		{status: `{"claudeAccounts":true}`, want: map[string]bool{"native": true, "claude-code": true, "codex": false}},
		{status: `{}`, want: map[string]bool{"native": true, "claude-code": false, "codex": false}},
	} {
		var status Status
		if err := json.Unmarshal([]byte(tt.status), &status); err != nil {
			t.Fatal(err)
		}
		for name, want := range tt.want {
			if got := status.HasBackend(name); got != want {
				t.Errorf("%s: HasBackend(%q) = %v, want %v", tt.status, name, got, want)
			}
		}
	}
}
