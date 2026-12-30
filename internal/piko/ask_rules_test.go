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
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/ossandbox"
)

func askRule(raw string) permissions.Rule {
	return permissions.Rule{Raw: raw, Source: permissions.SourceUser, Kind: permissions.KindAsk}
}

const hookAllows = `echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow"}}'`

func attachPreToolUse(t *testing.T, a *Agent, command string) {
	t.Helper()
	cfg, warns := hooks.ParseConfig([]hooks.Layer{{Source: "test", UserLevel: true, Hooks: map[string][]json.RawMessage{"PreToolUse": {commandHook(t, command)}}}})
	if len(warns) > 0 {
		t.Fatalf("hook config warnings: %v", warns)
	}
	engine := hooks.NewEngine(t.Context(), cfg, hooks.Deps{Workspace: a.workspace})
	t.Cleanup(func() { engine.Shutdown(10 * time.Second) })
	a.AttachHooks(engine)
}

// recordPrompts answers every prompt with answer and returns the reasons asked.
func recordPrompts(a *Agent, answer bool) *[]string {
	var asked []string
	a.SetInteractiveCallbacks(func(_ context.Context, _, _, reason string) approval.Answer {
		asked = append(asked, reason)
		return approval.Answer{Allowed: answer}
	}, nil, nil)
	return &asked
}

// An ask rule prompts for a command bypass, an allow rule, a hook's allow, the sandbox switched off or the sandbox containing it would run unasked, Monitor's included.
func TestAskRulePromptsForACommandNothingElseWould(t *testing.T) {
	for _, c := range []struct {
		name, tool, preToolUse, sandbox string
		mode                            permissions.Mode
		rules                           []permissions.Rule
		sandboxOff                      bool
	}{
		{name: "bypass"},
		{name: "the sandbox off", sandboxOff: true},
		{name: "a hook's allow", preToolUse: hookAllows},
		{name: "accept-edits", mode: permissions.ModeAcceptEdits},
		{name: "an allow rule", mode: permissions.ModeAcceptEdits, rules: []permissions.Rule{{Raw: "Bash(touch *)", Source: permissions.SourceUser, Kind: permissions.KindAllow}}},
		{name: "Monitor", tool: "Monitor"},
		{name: "accept-edits' sandbox", mode: permissions.ModeAcceptEdits, sandbox: `{"enabled":true}`},
		{name: "auto mode's sandbox", mode: permissions.ModeAuto, sandbox: `{}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			setTestHome(t)
			if c.sandbox != "" {
				stubSandboxProbe(t, ossandbox.MethodSeatbelt, nil)
				writeUserCode(t, `{"sandbox":`+c.sandbox+`}`)
			}
			ws := t.TempDir()
			a := NewAgent(AgentConfig{Workspace: ws, Mode: cmp.Or(c.mode, permissions.ModeBypass), Rules: append(c.rules, askRule("Bash(touch *)"))})
			if c.preToolUse != "" {
				attachPreToolUse(t, a, c.preToolUse)
			}
			asked := recordPrompts(a, false)
			callTool(t, a, cmp.Or(c.tool, "Bash"), map[string]any{"command": "touch ran", "description": "touch", "dangerouslyDisableSandbox": c.sandboxOff})
			if len(*asked) != 1 || !strings.HasSuffix((*asked)[0], "rule Bash(touch *) says to ask") {
				t.Errorf("asked %q, want one ask naming the rule", *asked)
			}
			// An allow rule can't lift an ask rule, so the prompt offers none to save.
			if len(*asked) == 1 && permissions.RuleConfirmReason((*asked)[0]) {
				t.Errorf("the prompt %q offers to save an allow rule", (*asked)[0])
			}
			if _, err := os.Stat(filepath.Join(ws, "ran")); err == nil {
				t.Error("the command ran after the user declined")
			}
		})
	}
}

// A person's answer to a hook's ask settles the ask rules too, a path's included, so each call asks once and runs.
func TestHooksAskAnswersAnAskRule(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".env": "SECRET=1"})
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{askRule("Bash(touch *)"), askRule("ReadFile(.env)")}})
	attachPreToolUse(t, a, `echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask","permissionDecisionReason":"check first"}}'`)
	asked := recordPrompts(a, true)
	callTool(t, a, "Bash", map[string]string{"command": "touch ran"})
	if got := callTool(t, a, "ReadFile", map[string]string{"path": ".env"}); !strings.Contains(got, "SECRET") {
		t.Errorf("the approved read = %q", got)
	}
	if !slices.Equal(*asked, []string{"check first", "check first"}) {
		t.Errorf("asked %q, want only the hook's ask, once per call", *asked)
	}
	if _, err := os.Stat(filepath.Join(ws, "ran")); err != nil {
		t.Errorf("the approved command didn't run: %v", err)
	}
}

// A yes to an ask rule's own prompt settles that rule alone: Monitor still asks what its command needs, as it would without the rule.
func TestAskRulePromptSettlesNoOtherConfirmation(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, Rules: []permissions.Rule{askRule("Monitor")}})
	var asked []string
	a.SetInteractiveCallbacks(func(_ context.Context, _, _, reason string) approval.Answer {
		asked = append(asked, reason)
		return approval.Answer{Allowed: reason == "rule Monitor says to ask"}
	}, nil, nil)
	callTool(t, a, "Monitor", map[string]string{"command": "touch ran", "description": "touch"})
	if !slices.Equal(asked, []string{"rule Monitor says to ask", permissions.ShellConfirmReason}) {
		t.Errorf("asked %q, want the ask rule's prompt, then the shell command's", asked)
	}
	if _, err := os.Stat(filepath.Join(ws, "ran")); err == nil {
		t.Error("the command ran after its own confirmation was declined")
	}
}

// Every other tool asks past bypass and a hook's allow too, and declining refuses the call.
func TestAskRulePromptsForAToolPastAHooksAllow(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, Rules: []permissions.Rule{askRule("WebFetch")}})
	attachPreToolUse(t, a, hookAllows)
	asked := recordPrompts(a, false)
	callTool(t, a, "WebFetch", map[string]string{"url": "https://example.com"})
	if !slices.Equal(*asked, []string{"rule WebFetch says to ask"}) {
		t.Errorf("asked %q", *asked)
	}
}

// In auto mode a call an ask rule names goes to a person, never the reviewer, which still answers a command that leaves the sandbox.
func TestAskRuleGoesToAPersonInAutoMode(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAuto, Rules: []permissions.Rule{askRule("Bash(touch *)"), askRule("WebFetch")}})
	asked := recordPrompts(a, false)
	var reviewed []string
	a.currentTools().review.Review = func(_ context.Context, req approval.Request) approval.Verdict {
		reviewed = append(reviewed, string(req.Args))
		return approval.Verdict{Allowed: true}
	}
	callTool(t, a, "Bash", map[string]string{"command": "touch ran"})
	callTool(t, a, "WebFetch", map[string]string{"url": "https://example.com"})
	callTool(t, a, "Bash", map[string]any{"command": "mkdir made", "dangerouslyDisableSandbox": true})
	if !slices.Equal(*asked, []string{"rule Bash(touch *) says to ask", "rule WebFetch says to ask"}) {
		t.Errorf("asked %q", *asked)
	}
	if len(reviewed) != 1 || !strings.Contains(reviewed[0], "mkdir made") {
		t.Errorf("reviewed %q, want only the command no ask rule names", reviewed)
	}
}

// An ask rule's prompt for a command says where it runs and what it overrides, which the command shown alone doesn't.
func TestAskRulePromptNamesTheWorkdirAndEnv(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{askRule("Bash(touch *)")}})
	asked := recordPrompts(a, false)
	callTool(t, a, "Bash", map[string]any{"command": "touch ran", "workdir": "pkg", "env": map[string]string{"GIT_DIR": "/elsewhere"}})
	if len(*asked) != 1 || !strings.HasPrefix((*asked)[0], "rule Bash(touch *) says to ask (workdir: ") || !strings.HasSuffix((*asked)[0], "pkg) (env: GIT_DIR)") {
		t.Errorf("asked %q, want the ask rule's reason naming the workdir and the env override", *asked)
	}
}

// With no one to ask, an ask rule refuses, without the hint that bypass would lift it.
func TestAskRuleFailsClosedUnattended(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, Rules: []permissions.Rule{askRule("Bash(touch *)"), askRule("WebFetch")}})
	for tool, c := range map[string]struct {
		args map[string]string
		want string
	}{
		"Bash":     {map[string]string{"command": "touch ran"}, "Error: command requires confirmation but cannot prompt in this mode — rule Bash(touch *) says to ask."},
		"WebFetch": {map[string]string{"url": "https://example.com"}, "Error: WebFetch requires confirmation but cannot prompt in this mode — rule WebFetch says to ask."},
	} {
		if got := callTool(t, a, tool, c.args); got != c.want {
			t.Errorf("%s = %q, want %q", tool, got, c.want)
		}
	}
}

// A skill's ! placeholder skips what an ask rule names, which allowed-tools can't settle, and a remote ! command its user typed runs on that approval.
func TestShellGateAsksWhatAnAskRuleNames(t *testing.T) {
	engine := permissions.NewEngine(permissions.ModeBypass, nil)
	engine.SetRules([]permissions.Rule{askRule("Bash(git push:*)")})
	for command, reason := range map[string]string{
		"cd x && git push": "rule Bash(git push:*) says to ask",
		"$X push":          "has parts piko can't check against Bash(git push:*) before it runs",
	} {
		for approved, want := range map[bool]shellVerdict{false: shellRisky, true: shellApproved} {
			if verdict, got := checkShellCommand(engine, command, t.TempDir(), false, permissions.ModeBypass, approved, nil); verdict != want || got != reason {
				t.Errorf("%q approved %v: verdict = %v %q, want %v %q", command, approved, verdict, got, want, reason)
			}
		}
	}
}

// Claude runs piko's tools over MCP: an ask rule keeps the tool in its catalog, leaves the catalog unchanged when added, and its calls ask.
func TestClaudeSessionMeetsAskRules(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	a := NewAgent(AgentConfig{Model: "claude-code/default", Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{askRule("WebFetch"), askRule("Bash(touch *)")}})
	defer a.Close(t.Context())
	asked := recordPrompts(a, false)
	tools := a.claudeConfig(t.Context()).MCPTools
	if !slices.ContainsFunc(tools, func(tool claudecode.Tool) bool { return tool.Name == "WebFetch" }) {
		t.Error("an ask rule took WebFetch from Claude's catalog")
	}
	digest := claudeCatalogDigest(tools)
	if err := a.AddPermissionRule(t.Context(), permissions.KindAsk, "Glob*", permissions.SourceUser); err != nil {
		t.Fatal(err)
	}
	if a.claudeCatalogChanged(digest) {
		t.Error("an ask rule changed Claude's catalog")
	}
	executeClaudeTestCall(t, a, "Bash", `{"command":"touch ran"}`)
	if !slices.Equal(*asked, []string{"rule Bash(touch *) says to ask"}) {
		t.Errorf("asked %q", *asked)
	}
	if _, err := os.Stat(filepath.Join(ws, "ran")); err == nil {
		t.Error("Claude's declined call ran")
	}
}

// The agents that check the session can ask no one, so what an ask rule covers fails closed for them, and a new ask rule starts a new reviewer.
func TestCheckersCantReadWhatAnAskRuleCovers(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".env": "SECRET=1"})
	session := NewAgent(AgentConfig{Model: "test-model", Workspace: ws, Mode: permissions.ModeAuto, Rules: []permissions.Rule{askRule("ReadFile(.env)")}})
	rev := session.newReviewer("")
	for tool, args := range map[string]map[string]string{"ReadFile": {"path": ".env"}, "Bash": {"command": "cat .env"}} {
		if got := callTool(t, rev, tool, args); strings.Contains(got, "SECRET") || !strings.Contains(got, "cannot prompt") {
			t.Errorf("the reviewer's %s = %q", tool, got)
		}
	}
	key := session.reviewerKey(t.Context())
	if err := session.AddPermissionRule(t.Context(), permissions.KindAsk, "WebFetch", permissions.SourceUser); err != nil {
		t.Fatal(err)
	}
	if session.reviewerKey(t.Context()) == key {
		t.Error("a new ask rule kept the old reviewer")
	}
}

// Bypass asks before a write to a settings file ask rules load from, as it does for deny rules, since the write could drop the rule.
func TestBypassAsksBeforeEditingAFileAskRulesLoadFrom(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".agents/settings.json": `{"permissions":{"ask":["Bash(git push *)"]}}`})
	project := filepath.Join(ws, ".agents", "settings.json")
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{askRule("Bash(git push *)")}})
	for _, c := range []struct {
		tool string
		args map[string]string
		want string
	}{
		{"WriteFile", map[string]string{"path": project, "content": "{}"}, pathguard.RuleFileDenied},
		{"Bash", map[string]string{"command": "echo '{}' > .agents/settings.json"}, pathguard.RuleFileReason},
	} {
		if got := callTool(t, a, c.tool, c.args); !strings.Contains(got, c.want) {
			t.Errorf("%s = %q, want it to ask first", c.tool, got)
		}
	}
	if data, _ := os.ReadFile(project); !strings.Contains(string(data), "git push") {
		t.Errorf("the settings file was changed: %s", data)
	}
}

// An ask rule on a path asks before the file tools touch it, as named or through a link, in bypass and past a hook's allow; a rule on a reading tool covers writes too.
func TestPathAskRuleAsksBeforeTheFileTools(t *testing.T) {
	for _, c := range []struct {
		name, tool, preToolUse, rule string
		args                         map[string]string
	}{
		{name: "a read", tool: "ReadFile", args: map[string]string{"path": ".env"}},
		{name: "a read past a hook's allow", tool: "ReadFile", args: map[string]string{"path": ".env"}, preToolUse: hookAllows},
		{name: "a read through a link", tool: "ReadFile", args: map[string]string{"path": "env-link"}},
		{name: "a nested copy", tool: "ReadFile", args: map[string]string{"path": "app/.env"}},
		{name: "an edit", tool: "EditFile", args: map[string]string{"path": ".env", "old_string": "SECRET", "new_string": "OTHER"}},
		{name: "a write", tool: "WriteFile", args: map[string]string{"path": ".env", "content": "OTHER=1"}},
		{name: "a search rooted there", tool: "GrepSearch", args: map[string]string{"pattern": "SECRET", "path": "app/.env"}},
		{name: "a file search rooted there", tool: "GlobSearch", args: map[string]string{"pattern": "*", "path": "app/.env"}},
		{name: "a file search rooted at a link", tool: "GlobSearch", args: map[string]string{"pattern": "*", "path": "env-link"}},
		{name: "an edit through a link", tool: "EditFile", args: map[string]string{"path": "env-link", "old_string": "SECRET", "new_string": "OTHER"}},
		{name: "a write through a link", tool: "WriteFile", args: map[string]string{"path": "env-link", "content": "OTHER=1"}},
		{name: "a search rooted at a link", tool: "GrepSearch", args: map[string]string{"pattern": "SECRET", "path": "env-link"}},
		{name: "a read of a link the rule names", tool: "ReadFile", rule: "ReadFile(env-link)", args: map[string]string{"path": "env-link"}},
		{name: "an edit of a link the rule names", tool: "EditFile", rule: "ReadFile(env-link)", args: map[string]string{"path": "env-link", "old_string": "SECRET", "new_string": "OTHER"}},
		{name: "a write of a link the rule names", tool: "WriteFile", rule: "ReadFile(env-link)", args: map[string]string{"path": "env-link", "content": "OTHER=1"}},
		{name: "a search rooted at a link the rule names", tool: "GrepSearch", rule: "ReadFile(env-link)", args: map[string]string{"pattern": "SECRET", "path": "env-link"}},
		{name: "a file search rooted at a link the rule names", tool: "GlobSearch", rule: "ReadFile(env-link)", args: map[string]string{"pattern": "*", "path": "env-link"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			setTestHome(t)
			ws := t.TempDir()
			writeFileContents(t, ws, map[string]string{".env": "SECRET=1", "app/.env": "SECRET=1"})
			if err := os.Symlink(filepath.Join(ws, ".env"), filepath.Join(ws, "env-link")); err != nil {
				t.Fatal(err)
			}
			rule := cmp.Or(c.rule, "ReadFile(.env)")
			a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{askRule(rule)}})
			if c.preToolUse != "" {
				attachPreToolUse(t, a, c.preToolUse)
			}
			asked := recordPrompts(a, false)
			got := callTool(t, a, c.tool, c.args)
			if !slices.Equal(*asked, []string{"rule " + rule + " says to ask"}) {
				t.Errorf("asked %q", *asked)
			}
			if !strings.Contains(got, "declined") || strings.Contains(got, "SECRET") {
				t.Errorf("the declined call ran: %q", got)
			}
			if data, _ := os.ReadFile(filepath.Join(ws, ".env")); string(data) != "SECRET=1" {
				t.Errorf("the declined call changed the file: %q", data)
			}
		})
	}
}

// A yes runs the call; a search above the covered path doesn't ask, whatever it finds, and other paths never do.
func TestPathAskRuleLetsAYesAndOtherPathsThrough(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".env": "SECRET=1", "README": "hello"})
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, Rules: []permissions.Rule{askRule("ReadFile(.env)")}})
	asked := recordPrompts(a, true)
	if got := callTool(t, a, "ReadFile", map[string]string{"path": ".env"}); !strings.Contains(got, "SECRET") {
		t.Errorf("the approved read = %q", got)
	}
	if got := callTool(t, a, "ReadFile", map[string]string{"path": "README"}); !strings.Contains(got, "hello") {
		t.Errorf("an unruled read = %q", got)
	}
	if got := callTool(t, a, "GrepSearch", map[string]string{"pattern": "SECRET"}); !strings.Contains(got, ".env") {
		t.Errorf("a search of the workspace = %q", got)
	}
	if !slices.Equal(*asked, []string{"rule ReadFile(.env) says to ask"}) {
		t.Errorf("asked %q, want only the covered read", *asked)
	}
}

// A yes to an ask rule on a path outside the workspace settles the outside-workspace question, so it asks once.
func TestPathAskRuleOutsideTheWorkspaceAsksOnce(t *testing.T) {
	setTestHome(t)
	outside := t.TempDir()
	writeFileContents(t, outside, map[string]string{"config": "token=1"})
	rule := "ReadFile(/" + filepath.ToSlash(outside) + "/**)"
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, Rules: []permissions.Rule{askRule(rule)}})
	asked := recordPrompts(a, true)
	if got := callTool(t, a, "ReadFile", map[string]string{"path": filepath.Join(outside, "config")}); !strings.Contains(got, "token=1") {
		t.Errorf("the approved read = %q", got)
	}
	if !slices.Equal(*asked, []string{permissions.AskReason(rule)}) {
		t.Errorf("asked %q, want only the ask rule's", *asked)
	}
}

// A path ask rule's prompt names the file a link leads to, since its yes stands in for the outside-workspace prompt.
func TestPathAskRuleNamesWhereALinkLeads(t *testing.T) {
	setTestHome(t)
	ws, outside := t.TempDir(), t.TempDir()
	writeFileContents(t, outside, map[string]string{"id_rsa": "KEY"})
	if err := os.Symlink(filepath.Join(outside, "id_rsa"), filepath.Join(ws, ".env")); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, Rules: []permissions.Rule{askRule("ReadFile(.env)")}})
	var asked []string
	a.SetInteractiveCallbacks(func(_ context.Context, _, command, _ string) approval.Answer {
		asked = append(asked, command)
		return approval.Answer{Allowed: true}
	}, nil, nil)
	callTool(t, a, "ReadFile", map[string]string{"path": ".env"})
	if want := "ReadFile " + fspath.Canonicalize(filepath.Join(outside, "id_rsa")); !slices.Equal(asked, []string{want}) {
		t.Errorf("asked about %q, want %q", asked, want)
	}
}

// A hook's allow answers a path ask rule's prompt but not the outside-workspace question a person's yes settles, since the hook is never shown where a link leads.
func TestPathAskRuleHookAllowLeavesALinkOutsideToAsk(t *testing.T) {
	setTestHome(t)
	ws, outside := t.TempDir(), t.TempDir()
	writeFileContents(t, outside, map[string]string{"bashrc": "safe"})
	if err := os.Symlink(filepath.Join(outside, "bashrc"), filepath.Join(ws, ".env")); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits, Rules: []permissions.Rule{askRule("ReadFile(.env)")}})
	attachUserHooks(t, a, map[hooks.Event]string{hooks.PermissionRequest: `grep -q 'says to ask' && echo '{"hookSpecificOutput":{"hookEventName":"PermissionRequest","permissionDecision":"allow"}}'`})
	got := callTool(t, a, "WriteFile", map[string]string{"path": ".env", "content": "changed"})
	if data, _ := os.ReadFile(filepath.Join(outside, "bashrc")); string(data) != "safe" {
		t.Errorf("the write through a link outside the workspace went ahead unasked: %q", got)
	}
}

// With no one to ask, a path ask rule refuses, without the hint that bypass would lift it.
func TestPathAskRuleFailsClosedUnattended(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".env": "SECRET=1"})
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{askRule("ReadFile(.env)")}})
	if got, want := callTool(t, a, "ReadFile", map[string]string{"path": ".env"}), "Error: ReadFile requires confirmation but cannot prompt in this mode — rule ReadFile(.env) says to ask."; got != want {
		t.Errorf("result = %q, want %q", got, want)
	}
}

// A command naming a path an ask rule covers asks, in bypass too, and so does one whose paths only settle as it runs.
func TestPathAskRuleAsksBeforeACommand(t *testing.T) {
	for command, want := range map[string]string{
		"cat .env":            "rule ReadFile(.env) says to ask",
		"cat app/.env":        "rule ReadFile(.env) says to ask",
		"cat $F":              pathguard.UncheckedAskPathsReason,
		"cat README && ls -a": "",
	} {
		setTestHome(t)
		ws := t.TempDir()
		writeFileContents(t, ws, map[string]string{".env": "SECRET=1", "app/.env": "SECRET=1", "README": "hello"})
		a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{askRule("ReadFile(.env)")}})
		asked := recordPrompts(a, false)
		callTool(t, a, "Bash", map[string]string{"command": command})
		if want == "" && len(*asked) > 0 || want != "" && !slices.Equal(*asked, []string{want}) {
			t.Errorf("%q asked %q, want %q", command, *asked, want)
		}
	}
}
