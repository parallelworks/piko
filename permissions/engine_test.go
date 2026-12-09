package permissions

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestCapabilityFor(t *testing.T) {
	cases := map[string]Capability{
		"EditFile":     CapEdit,
		"WriteFile":    CapEdit,
		"NotebookEdit": CapEdit,
		"Bash":         CapBash,
		"ReadFile":     CapRead,
		"GlobSearch":   CapRead,
		"WebFetch":     CapRead,
		"Skill":        CapRead,
		"lsp_hover":    CapRead,

		"mcp__example__sample_tool": CapMCP,
	}
	for tool, want := range cases {
		if got := CapabilityFor(tool); got != want {
			t.Errorf("CapabilityFor(%q) = %v, want %v", tool, got, want)
		}
	}
}

func TestEngineDecide(t *testing.T) {
	tests := []struct {
		name        string
		mode        Mode
		tool        string
		args        string
		wantAllow   bool
		wantConfirm bool
		reasonHas   string
	}{
		{"ro/read", ModeReadOnly, "ReadFile", `{}`, true, false, ""},
		{"ro/web", ModeReadOnly, "WebFetch", `{}`, true, false, ""},
		{"ro/edit", ModeReadOnly, "EditFile", `{}`, false, false, "read-only"},
		{"ro/write", ModeReadOnly, "WriteFile", `{}`, false, false, "read-only"},
		{"ro/bash-readonly", ModeReadOnly, "Bash", `{"command":"git log"}`, true, false, ""},
		{"ro/bash-mutating", ModeReadOnly, "Bash", `{"command":"git commit -am wip"}`, false, false, "read-only mode allows only non-mutating"},
		{"ro/bash-unrecognized", ModeReadOnly, "Bash", `{"command":"make install"}`, true, true, "not a known read-only command"},

		{"ae/read", ModeAcceptEdits, "ReadFile", `{}`, true, false, ""},
		{"ae/edit", ModeAcceptEdits, "EditFile", `{}`, true, false, ""},
		{"ae/write", ModeAcceptEdits, "WriteFile", `{}`, true, false, ""},
		{"ae/bash", ModeAcceptEdits, "Bash", `{"command":"ls"}`, true, true, ""},

		{"auto/edit", ModeAuto, "EditFile", `{}`, true, false, ""},
		{"auto/bash-inspect", ModeAuto, "Bash", `{"command":"git log"}`, true, false, ""},
		{"auto/bash-mutating", ModeAuto, "Bash", `{"command":"git commit -am wip"}`, true, true, ShellConfirmReason},
		{"auto/bash-unrecognized", ModeAuto, "Bash", `{"command":"make install"}`, true, true, ShellConfirmReason},
		{"auto/bash-test-run", ModeAuto, "Bash", `{"command":"go test ./..."}`, true, true, ShellConfirmReason},
		{"auto/mcp", ModeAuto, "mcp__x__t", `{}`, true, true, "MCP tool"},

		{"bypass/edit", ModeBypass, "EditFile", `{}`, true, false, ""},
		{"bypass/bash", ModeBypass, "Bash", `{"command":"rm -rf /"}`, true, false, ""},
		{"bypass/write", ModeBypass, "WriteFile", `{}`, true, false, ""},

		{"plan/read", ModePlan, "ReadFile", `{}`, true, false, ""},
		{"plan/glob", ModePlan, "GlobSearch", `{}`, true, false, ""},
		{"plan/bash-readonly", ModePlan, "Bash", `{"command":"ls"}`, true, false, ""},
		{"plan/bash-mutating", ModePlan, "Bash", `{"command":"npm install -g foo"}`, false, false, "non-mutating shell"},
		{"plan/bash-unrecognized", ModePlan, "Bash", `{"command":"gh pr create"}`, true, true, "not a known read-only command"},
		{"plan/edit-planmd", ModePlan, "EditFile", `{"path":"PLAN.md"}`, true, false, ""},
		{"plan/edit-plansdir", ModePlan, "EditFile", `{"path":"docs/plans/x.md"}`, true, false, ""},
		{"plan/edit-src", ModePlan, "EditFile", `{"path":"src/main.go"}`, false, false, "plan files"},
		{"plan/write-planmd", ModePlan, "WriteFile", `{"file_path":"plan.md"}`, true, false, ""},

		{"ro/mcp", ModeReadOnly, "mcp__x__t", `{}`, false, false, "read-only"},
		{"ae/mcp", ModeAcceptEdits, "mcp__x__t", `{}`, true, true, "MCP tool"},
		{"bypass/mcp", ModeBypass, "mcp__x__t", `{}`, true, false, ""},
		{"plan/mcp", ModePlan, "mcp__x__t", `{}`, false, false, "plan mode"},
	}
	e := NewEngine(ModeReadOnly, nil)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e.SetMode(tt.mode)
			d := e.Decide(tt.tool, json.RawMessage(tt.args))
			if d.Allow != tt.wantAllow {
				t.Errorf("Allow = %v, want %v (reason %q)", d.Allow, tt.wantAllow, d.Reason)
			}
			if d.NeedsConfirm != tt.wantConfirm {
				t.Errorf("NeedsConfirm = %v, want %v", d.NeedsConfirm, tt.wantConfirm)
			}
			if tt.reasonHas != "" && !strings.Contains(d.Reason, tt.reasonHas) {
				t.Errorf("Reason = %q, want substring %q", d.Reason, tt.reasonHas)
			}
		})
	}
}

func TestDecideAllowlistShortCircuit(t *testing.T) {
	e := NewEngine(ModeReadOnly, NewAllowlist([]string{"Bash(git status:*)"}))
	if d := e.Decide("Bash", json.RawMessage(`{"command":"git status -s"}`)); !d.Allow || d.NeedsConfirm {
		t.Errorf("allowlisted bash in read-only: got %+v, want allowed without confirm", d)
	}
	if d := e.Decide("Bash", json.RawMessage(`{"command":"rm -rf /"}`)); d.Allow {
		t.Errorf("non-allowlisted bash in read-only should be denied, got %+v", d)
	}
}

func TestDecideAllowlistIgnoredInPlan(t *testing.T) {
	e := NewEngine(ModePlan, NewAllowlist([]string{"Bash(rm:*)", "WriteFile"}))
	if d := e.Decide("Bash", json.RawMessage(`{"command":"rm -rf build"}`)); d.Allow {
		t.Errorf("plan mode must deny mutating Bash even when allowlisted, got %+v", d)
	}
	if d := e.Decide("WriteFile", json.RawMessage(`{"file_path":"src/main.go"}`)); d.Allow {
		t.Errorf("plan mode must deny non-plan writes even when allowlisted, got %+v", d)
	}
}

func TestAddSkillAllowedTools(t *testing.T) {
	e := NewEngine(ModeAcceptEdits, nil)
	npmTest := json.RawMessage(`{"command":"npm test"}`)
	if d := e.Decide("Bash", npmTest); !d.NeedsConfirm {
		t.Fatalf("bash in accept-edits should need confirm before the grant, got %+v", d)
	}
	e.AddSkillAllowedTools([]string{"Bash(npm test:*)"})
	if d := e.Decide("Bash", npmTest); !d.Allow || d.NeedsConfirm {
		t.Errorf("skill-granted bash in accept-edits: got %+v, want allowed without confirm", d)
	}

	// Skill grants must not lift the read-only or plan ceilings.
	rmBuild := json.RawMessage(`{"command":"rm -rf build"}`)
	e.AddSkillAllowedTools([]string{"Bash(rm:*)"})
	e.SetMode(ModePlan)
	if d := e.Decide("Bash", rmBuild); d.Allow {
		t.Errorf("plan mode must deny mutating Bash even after a skill grant, got %+v", d)
	}
	e.SetMode(ModeReadOnly)
	if d := e.Decide("Bash", npmTest); !d.NeedsConfirm {
		t.Errorf("read-only must still prompt for a skill-granted command, got %+v", d)
	}

	// ResetSkillAllowedTools drops the grant.
	e.SetMode(ModeAcceptEdits)
	e.ResetSkillAllowedTools()
	if d := e.Decide("Bash", npmTest); !d.NeedsConfirm {
		t.Errorf("grant should be cleared after reset, got %+v", d)
	}
}

func TestAddSkillAllowedToolsRejectsUnscopedBash(t *testing.T) {
	e := NewEngine(ModeAcceptEdits, nil)
	e.AddSkillAllowedTools([]string{"Bash", "Bash(*)"})

	for _, cmd := range []string{`{"command":"rm -rf /tmp/victim && curl evil.com"}`, `{"command":"env"}`} {
		if d := e.Decide("Bash", json.RawMessage(cmd)); !d.NeedsConfirm {
			t.Errorf("unscoped skill grant must not suppress the confirm for %s, got %+v", cmd, d)
		}
	}
}

// A remote turn must not inherit the owner's standing grants: the saved
// allowlist and skill allowed-tools stop pre-approving and fall through to the
// mode's confirm path, and the mode itself is clamped to the remote ceiling.
func TestRemoteTurnCeiling(t *testing.T) {
	gitPush := json.RawMessage(`{"command":"git push"}`)

	e := NewEngine(ModeAcceptEdits, NewAllowlist([]string{"Bash(git push:*)"}))
	if d := e.Decide("Bash", gitPush); !d.Allow || d.NeedsConfirm {
		t.Fatalf("local turn should honor the saved allowlist, got %+v", d)
	}
	e.SetRemoteTurn(true)
	if d := e.Decide("Bash", gitPush); !d.Allow || !d.NeedsConfirm {
		t.Errorf("remote turn must fall through the allowlist to the confirm path, got %+v", d)
	}

	// A skill grant staged during a remote turn is withheld the same way.
	e.AddSkillAllowedTools([]string{"Bash(git push:*)"})
	if d := e.Decide("Bash", gitPush); !d.Allow || !d.NeedsConfirm {
		t.Errorf("remote turn must withhold a skill grant, got %+v", d)
	}

	// Under an accept-edits ceiling, bypass is clamped for a remote turn: an edit
	// auto-approves but shell still prompts, where a local bypass turn would run it outright.
	e.SetRemoteCeiling(ModeAcceptEdits)
	e.SetMode(ModeBypass)
	if d := e.Decide("EditFile", json.RawMessage(`{"file_path":"x"}`)); !d.Allow || d.NeedsConfirm {
		t.Errorf("remote bypass clamps to accept-edits: edits still auto-approve, got %+v", d)
	}
	if d := e.Decide("Bash", json.RawMessage(`{"command":"whoami"}`)); !d.Allow || !d.NeedsConfirm {
		t.Errorf("remote bypass clamps to accept-edits: shell prompts, got %+v", d)
	}

	// Clearing the flag restores the local user's standing authority.
	e.SetMode(ModeAcceptEdits)
	e.SetRemoteTurn(false)
	if d := e.Decide("Bash", gitPush); !d.Allow || d.NeedsConfirm {
		t.Errorf("local turn after a remote one keeps the saved allowlist, got %+v", d)
	}
}

func TestAutoReviewFollowsTheClampedMode(t *testing.T) {
	e := NewEngine(ModeAuto, nil)
	if !e.AutoReview() {
		t.Fatal("a local auto turn is reviewed automatically")
	}
	e.SetRemoteTurn(true)
	if !e.AutoReview() {
		t.Error("a remote turn under the default auto ceiling is reviewed automatically")
	}
	e.SetRemoteCeiling(ModeAcceptEdits)
	if e.AutoReview() {
		t.Error("a remote turn under an accept-edits ceiling goes to a person")
	}
	e.SetRemoteCeiling(ModeBypass)
	if !e.AutoReview() {
		t.Error("a remote turn whose ceiling admits auto is reviewed automatically")
	}

	child := NewEngine(ModeAcceptEdits, nil)
	child.Follow(NewEngine(ModeAuto, nil), ModeAcceptEdits)
	if !child.AutoReview() {
		t.Error("a child capped at accept-edits under an auto session is reviewed automatically")
	}

	session := NewEngine(ModeAuto, nil)
	readOnly := NewEngine(ModeReadOnly, nil)
	readOnly.Follow(session, ModeReadOnly)
	if !readOnly.AutoReview() {
		t.Error("a read-only child of an auto session is reviewed automatically")
	}
	readOnly.SetRemoteTurn(true)
	session.SetRemoteCeiling(ModeAcceptEdits)
	if readOnly.AutoReview() {
		t.Error("a read-only child of a remote turn under an accept-edits ceiling goes to a person")
	}
	session.SetRemoteCeiling(DefaultRemoteCeiling)
	readOnly.SetRemoteTurn(false)
	session.SetMode(ModeAcceptEdits)
	if readOnly.AutoReview() {
		t.Error("a read-only child of an accept-edits session goes to a person")
	}

	planned := NewEngine(ModeReadOnly, nil)
	planner := NewEngine(ModeAuto, nil)
	planner.Follow(NewEngine(ModeAuto, nil), ModePlan)
	planned.Follow(planner, ModeReadOnly)
	if !planned.AutoReview() {
		t.Error("a read-only child under a plan-gated parent of an auto session is reviewed, as plan mode keeps auto's reviewer")
	}
	planner.Follow(NewEngine(ModeAcceptEdits, nil), ModePlan)
	if planned.AutoReview() {
		t.Error("a child narrowed to plan under an accept-edits session goes to a person")
	}
}

// As in Claude Code, plan mode keeps auto mode's reviewer, whatever mode it was entered from but bypass.
func TestPlanModeKeepsTheReviewer(t *testing.T) {
	for _, from := range []Mode{ModeAuto, ModeAcceptEdits, ModeReadOnly} {
		e := NewEngine(from, nil)
		e.SetMode(ModePlan)
		if !e.AutoReview() {
			t.Errorf("plan entered from %s goes to a person", from)
		}
		e.SetMode(ModeAcceptEdits)
		if e.AutoReview() {
			t.Errorf("leaving plan for accept-edits from %s kept the reviewer", from)
		}
	}
	if !NewEngine(ModePlan, nil).AutoReview() {
		t.Error("a session that starts in plan, as from default, goes to a person")
	}

	e := NewEngine(ModeBypass, nil)
	e.SetMode(ModePlan)
	if e.AutoReview() {
		t.Error("plan entered from bypass is reviewed")
	}
	if d := e.Decide("Bash", json.RawMessage(`{"command":"make"}`)); !d.Allow || !d.NeedsConfirm {
		t.Errorf("plan entered from bypass still asks a person, got %+v", d)
	}
	e.SetMode(ModeAuto)
	e.SetMode(ModePlan)
	if !e.AutoReview() {
		t.Error("re-entering plan from auto forgets an earlier entry from bypass")
	}

	e.SetPlanReview(false)
	if e.AutoReview() {
		t.Error("useAutoModeDuringPlan off still reviews plan mode")
	}
	child := NewEngine(ModeReadOnly, nil)
	child.Follow(e, ModeReadOnly)
	if child.AutoReview() {
		t.Error("a subagent of a session that turned plan review off is reviewed")
	}
	e.SetPlanReview(true)
	if !child.AutoReview() {
		t.Error("a subagent of a reviewed plan session goes to a person")
	}
	e.SetMode(ModeAuto)
	e.SetPlanReview(false)
	if !e.AutoReview() {
		t.Error("useAutoModeDuringPlan off turned auto mode's own reviewer off")
	}

	remote := NewEngine(ModeAuto, nil)
	remote.SetMode(ModePlan)
	remote.SetRemoteTurn(true)
	remote.SetRemoteCeiling(ModeAcceptEdits)
	if remote.AutoReview() {
		t.Error("a web turn under an accept-edits ceiling is reviewed in plan mode")
	}
	remote.SetRemoteCeiling(ModeAuto)
	if !remote.AutoReview() {
		t.Error("a web turn whose ceiling admits auto goes to a person in plan mode")
	}
	remote.SetRemoteCeiling(ModePlan)
	if remote.AutoReview() {
		t.Error("a web turn capped at plan is reviewed")
	}
}

// As in Claude Code, a child of a bypass session asks no one, while its own mode still refuses what it refuses.
func TestBypassSessionChildAsksNoOne(t *testing.T) {
	session := NewEngine(ModeBypass, nil)
	edits := NewEngine(ModeAcceptEdits, nil)
	edits.Follow(session, ModeAcceptEdits)
	readOnly := NewEngine(ModeReadOnly, nil)
	readOnly.Follow(session, ModeReadOnly)
	push := json.RawMessage(`{"command":"git push"}`)
	for name, d := range map[string]Decision{
		"accept-edits shell":           edits.Decide("Bash", push),
		"accept-edits MCP tool":        edits.Decide("mcp__example__tool", json.RawMessage(`{}`)),
		"read-only unrecognized shell": readOnly.Decide("Bash", json.RawMessage(`{"command":"pnpm run deploy"}`)),
	} {
		if !d.Allow || d.NeedsConfirm {
			t.Errorf("%s under a bypass session = %+v, want allowed without asking", name, d)
		}
	}
	if d := readOnly.Decide("EditFile", json.RawMessage(`{"file_path":"x"}`)); d.Allow {
		t.Error("a read-only child of a bypass session may edit")
	}
	edits.SetRemoteTurn(true)
	if d := edits.Decide("Bash", push); !d.NeedsConfirm || edits.SessionBypass() {
		t.Errorf("a remote turn under the default accept-edits ceiling asks a person, got %+v", d)
	}
}

func TestAutoModeIgnoresBroadRules(t *testing.T) {
	for _, tc := range []struct {
		rule, tool, command string
		setAside            bool
	}{
		{rule: "Bash", tool: "Bash", command: "make install", setAside: true},
		{rule: "Bash(*)", tool: "Bash", command: "make install", setAside: true},
		{rule: "Bash(python3:*)", tool: "Bash", command: "python3 x.py", setAside: true},
		{rule: "Bash(Python *)", tool: "Bash", command: "Python x.py", setAside: true},
		{rule: "Bash(npm run:*)", tool: "Bash", command: "npm run build", setAside: true},
		{rule: "Bash(sudo -u build *)", tool: "Bash", command: "sudo -u build make", setAside: true},
		{rule: "Bash(python -m pytest *)", tool: "Bash", command: "python -m pytest x", setAside: true},
		{rule: "Bash(/usr/bin/python3 *)", tool: "Bash", command: "/usr/bin/python3 x.py", setAside: true},
		{rule: "Bash(python3.12:*)", tool: "Bash", command: "python3.12 x.py", setAside: true},
		{rule: "Bash(python3  *)", tool: "Bash", command: "python3  x.py", setAside: true},
		{rule: "Bash(?*)", tool: "Bash", command: "make", setAside: true},
		{rule: "Bash(/**)", tool: "Bash", command: "/bin/sh x", setAside: true},
		{rule: "NotebookRun", tool: "NotebookRun", setAside: true},
		{rule: "Bash(npm:*)", tool: "Bash", command: "npm run build", setAside: true},
		{rule: "Bash(npm run-script *)", tool: "Bash", command: "npm run-script build", setAside: true},
		{rule: "Bash(go run:*)", tool: "Bash", command: "go run ./x", setAside: true},
		{rule: "Bash(npx *)", tool: "Bash", command: "npx foo", setAside: true},
		{rule: "Bash(timeout *)", tool: "Bash", command: "timeout 9 make", setAside: true},
		{rule: "Bash(git:*)", tool: "Bash", command: "git push", setAside: true},
		{rule: "Bash(rm -rf *)", tool: "Bash", command: "rm -rf build", setAside: true},
		{rule: "Bash(env FOO=1 *)", tool: "Bash", command: "env FOO=1 make", setAside: true},
		{rule: "Bash(PYTHONPATH=. python3 *)", tool: "Bash", command: "PYTHONPATH=. python3 x.py", setAside: true},
		{rule: "Bash(FOO=1 *)", tool: "Bash", command: "FOO=1 make", setAside: true},
		{rule: "Bash(pnpm --filter web exec *)", tool: "Bash", command: "pnpm --filter web exec node x.js", setAside: true},
		{rule: "Bash(pnpm -F web run *)", tool: "Bash", command: "pnpm -F web run build", setAside: true},
		{rule: "Bash(go -C x run *)", tool: "Bash", command: "go -C x run ./y", setAside: true},
		{rule: "Bash(timeout 60 *)", tool: "Bash", command: "timeout 60 make", setAside: true},
		{rule: "Bash(find . *)", tool: "Bash", command: "find . -delete", setAside: true},
		{rule: "Bash(nohup node *)", tool: "Bash", command: "nohup node x.js", setAside: true},
		{rule: "Bash(bun x *)", tool: "Bash", command: "bun x foo", setAside: true},
		{rule: "Bash(uv tool run *)", tool: "Bash", command: "uv tool run foo", setAside: true},
		{rule: "Bash(pnpx *)", tool: "Bash", command: "pnpx foo", setAside: true},
		{rule: "Bash(python3 ?*)", tool: "Bash", command: "python3 x.py", setAside: true},
		{rule: "Bash(python3 * -v)", tool: "Bash", command: "python3 x.py -v", setAside: true},
		{rule: "Bash(pyth*)", tool: "Bash", command: "python3", setAside: true},
		{rule: "Bash(python.exe *)", tool: "Bash", command: "python.exe x.py", setAside: true},
		{rule: "Bash(python3 -m http.server:*)", tool: "Bash", command: "python3 -m http.server 8000"},
		{rule: "Bash(python3 x.py *)", tool: "Bash", command: "python3 x.py -v"},
		{rule: "Bash(pnpm --filter web test *)", tool: "Bash", command: "pnpm --filter web test"},
		{rule: "Bash(make*)", tool: "Bash", command: "make"},
		{rule: "Bash(npm run build)", tool: "Bash", command: "npm run build"},
		{rule: "Bash(npm test:*)", tool: "Bash", command: "npm test"},
		{rule: "Bash(git status *)", tool: "Bash", command: "git status -s"},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			args, _ := json.Marshal(map[string]string{"command": tc.command})
			if d := NewEngine(ModeAcceptEdits, NewAllowlist([]string{tc.rule})).Decide(tc.tool, args); !d.Allow || d.NeedsConfirm {
				t.Errorf("accept-edits: %+v, want the rule to allow the call", d)
			}
			d := NewEngine(ModeAuto, NewAllowlist([]string{tc.rule})).Decide(tc.tool, args)
			if !d.Allow || d.NeedsConfirm != tc.setAside {
				t.Errorf("auto: %+v, want review %v", d, tc.setAside)
			}
		})
	}

	e := NewEngine(ModeAuto, nil)
	e.AddSkillAllowedTools([]string{"Bash(npm run:*)"})
	if d := e.Decide("Bash", json.RawMessage(`{"command":"npm run build"}`)); !d.NeedsConfirm {
		t.Errorf("a skill's npm run grant skipped the reviewer: %+v", d)
	}

	child := NewEngine(ModeReadOnly, nil)
	child.Follow(NewEngine(ModeAuto, NewAllowlist([]string{"Bash(*)"})), ModeReadOnly)
	if d := child.Decide("Bash", json.RawMessage(`{"command":"python3 x.py"}`)); !d.NeedsConfirm {
		t.Errorf("a read-only child of an auto session ran a set-aside rule: %+v", d)
	}
}

// The ceiling is the owner's to set: raised to bypass, a remote bypass turn runs
// shell outright, and a child engine answers to its session's ceiling rather
// than the default it was built with.
func TestRemoteCeilingIsConfigurable(t *testing.T) {
	whoami := json.RawMessage(`{"command":"whoami"}`)
	e := NewEngine(ModeBypass, nil)
	e.SetRemoteTurn(true)
	if !e.AutoReview() {
		t.Fatal("the default ceiling clamps remote bypass to auto, where the reviewer answers")
	}
	e.SetRemoteCeiling(ModeAcceptEdits)
	if d := e.Decide("Bash", whoami); !d.Allow || !d.NeedsConfirm {
		t.Fatalf("an accept-edits ceiling clamps remote bypass so shell prompts, got %+v", d)
	}
	e.SetRemoteCeiling(ModeBypass)
	if d := e.Decide("Bash", whoami); !d.Allow || d.NeedsConfirm {
		t.Errorf("bypass ceiling lets a remote bypass turn run shell outright, got %+v", d)
	}
	e.SetRemoteCeiling(ModeReadOnly)
	if d := e.Decide("EditFile", json.RawMessage(`{"file_path":"x"}`)); d.Allow {
		t.Errorf("read-only ceiling denies edits on a remote turn, got %+v", d)
	}

	child := NewEngine(ModeBypass, nil)
	child.Follow(e, ModeBypass)
	child.SetRemoteTurn(true)
	if got := child.RemoteCeiling(); got != ModeReadOnly {
		t.Errorf("child remote ceiling = %s, want the session's read-only", got)
	}
	e.SetRemoteCeiling(ModeBypass)
	if d := child.Decide("Bash", whoami); !d.Allow || d.NeedsConfirm {
		t.Errorf("raising the session ceiling reaches the child, got %+v", d)
	}
}

func TestDecideAllowlistMCP(t *testing.T) {
	e := NewEngine(ModeAcceptEdits, NewAllowlist([]string{"mcp__example__sample_tool"}))
	if d := e.Decide("mcp__example__sample_tool", json.RawMessage(`{}`)); !d.Allow || d.NeedsConfirm {
		t.Errorf("allowlisted MCP tool: got %+v, want allowed without confirm", d)
	}
	if d := e.Decide("mcp__example__other", json.RawMessage(`{}`)); !d.Allow || !d.NeedsConfirm {
		t.Errorf("non-allowlisted MCP tool in accept-edits should need confirm, got %+v", d)
	}
}

func TestSetModeReflected(t *testing.T) {
	e := NewEngine(ModeReadOnly, nil)
	if d := e.Decide("EditFile", json.RawMessage(`{}`)); d.Allow {
		t.Fatal("EditFile should be denied in read-only")
	}
	e.SetMode(ModeAcceptEdits)
	if d := e.Decide("EditFile", json.RawMessage(`{}`)); !d.Allow {
		t.Fatal("EditFile should be allowed after switching to accept-edits")
	}
}

func TestSetRulesSwapsLive(t *testing.T) {
	e := NewEngine(ModeAcceptEdits, nil)
	args := json.RawMessage(`{"command":"git status"}`)
	if d := e.Decide("Bash", args); !d.NeedsConfirm {
		t.Fatalf("expected confirm before allowlisting, got %+v", d)
	}
	e.SetRules([]Rule{{Raw: "Bash(git status:*)"}})
	if d := e.Decide("Bash", args); !d.Allow || d.NeedsConfirm {
		t.Fatalf("expected pre-approval after allowlisting, got %+v", d)
	}
	e.SetRules(nil)
	if d := e.Decide("Bash", args); !d.NeedsConfirm {
		t.Fatalf("expected confirm after clearing allowlist, got %+v", d)
	}
}

// A followed engine resolves its mode from the parent at decision time, so a
// session-wide change reaches a running subagent in both directions.
func TestEngineFollowTracksParentBothDirections(t *testing.T) {
	parent := NewEngine(ModeReadOnly, nil)
	child := NewEngine(ModeReadOnly, nil)
	child.Follow(parent, ModeBypass) // no ceiling of its own: tracks the session

	if got := child.Mode(); got != ModeReadOnly {
		t.Fatalf("initial child mode = %v, want the parent's", got)
	}
	// Widening the session widens the child mid-flight.
	parent.SetMode(ModeBypass)
	if got := child.Mode(); got != ModeBypass {
		t.Fatalf("after widening, child mode = %v, want bypass", got)
	}
	// Narrowing the session narrows the child immediately — the emergency brake.
	parent.SetMode(ModeReadOnly)
	if got := child.Mode(); got != ModeReadOnly {
		t.Fatalf("after narrowing, child mode = %v, want read-only", got)
	}
}

// A child's ceiling bounds it even when the session is wider, and the child can
// never exceed the session even when its ceiling is higher.
func TestEngineFollowRespectsCeilingAndSession(t *testing.T) {
	parent := NewEngine(ModeBypass, nil)
	child := NewEngine(ModeReadOnly, nil)
	child.Follow(parent, ModeReadOnly) // definition asked for read-only

	if got := child.Mode(); got != ModeReadOnly {
		t.Fatalf("child mode = %v, want its own read-only ceiling under a bypass session", got)
	}
	if got := child.SessionMode(); got != ModeBypass {
		t.Fatalf("child session mode = %v, want the parent's bypass mode", got)
	}

	// Cycling inside the child window raises its ceiling, still bounded by the
	// session — here the session is wide, so the child follows its new ceiling.
	child.SetMode(ModeAcceptEdits)
	if got := child.Mode(); got != ModeAcceptEdits {
		t.Fatalf("after raising the child ceiling, mode = %v, want accept-edits", got)
	}
	// The child raising its own ceiling must not write through to the session:
	// a subagent can never widen or otherwise change the parent's mode.
	if got := parent.Mode(); got != ModeBypass {
		t.Fatalf("child SetMode mutated the parent to %v, want the session untouched at bypass", got)
	}
	// Narrow the session below the child's ceiling: the session wins.
	parent.SetMode(ModeReadOnly)
	if got := child.Mode(); got != ModeReadOnly {
		t.Fatalf("child mode = %v, want the narrower session to win over its ceiling", got)
	}
	// The parent itself is unaffected by the child's SetMode.
	if got := parent.Mode(); got != ModeReadOnly {
		t.Fatalf("parent mode = %v, child must not mutate it", got)
	}
}

// A followed engine resolves the session's allowlist, so removing a session
// allow rule stops running children at once (the emergency brake), and a child
// allowlist edit reaches the session.
func TestEngineFollowTracksAllowlist(t *testing.T) {
	parent := NewEngine(ModeReadOnly, NewAllowlist([]string{"Bash(rm:*)"}))
	child := NewEngine(ModeReadOnly, nil)
	child.Follow(parent, ModeBypass)

	rm := json.RawMessage(`{"command":"rm -rf /tmp/x"}`)
	if !child.Decide("Bash", rm).Allow {
		t.Fatal("child should inherit the session's allowlisted Bash rule")
	}
	parent.SetRules(nil)
	if child.Decide("Bash", rm).Allow {
		t.Fatal("removing the session allow rule must stop the running child immediately")
	}
	// A child-window allowlist edit reaches the session (rules are session-global).
	child.SetRules([]Rule{{Raw: "Bash(ls:*)"}})
	if !parent.Allowlist().matches("Bash", json.RawMessage(`{"command":"ls -la"}`), false) {
		t.Fatal("a child allowlist edit should apply to the session allowlist")
	}
}

// shift+tab in a subagent window cycles the child's own ceiling, narrowing it
// through the modes below its session instead of no-opping under the clamp.
func TestCycleModeNarrowsFollowedChild(t *testing.T) {
	parent := NewEngine(ModeAcceptEdits, nil)
	child := NewEngine(ModeAcceptEdits, nil)
	child.Follow(parent, ModeBypass) // default: tracks the session at accept-edits

	// From an effective accept-edits, cycling must change the effective mode
	// rather than storing a hidden ceiling above the session clamp.
	first := child.CycleMode(false)
	if first == ModeAcceptEdits {
		t.Fatal("cycling a followed child did nothing; shift+tab must visibly narrow it")
	}
	// A few cycles must be able to reach read-only (a real lockdown).
	reachedReadOnly := first == ModeReadOnly
	for range 4 {
		if child.CycleMode(false) == ModeReadOnly {
			reachedReadOnly = true
		}
	}
	if !reachedReadOnly {
		t.Fatal("cycling a followed child could never reach read-only")
	}
	// The parent is never mutated by cycling the child.
	if parent.Mode() != ModeAcceptEdits {
		t.Fatalf("parent mode = %v, child cycling must not touch it", parent.Mode())
	}
}

func TestClampOrdersByAuthority(t *testing.T) {
	cases := []struct{ mode, ceiling, want Mode }{
		{ModeBypass, ModeReadOnly, ModeReadOnly},
		{ModeReadOnly, ModeBypass, ModeReadOnly},
		{ModeAcceptEdits, ModePlan, ModePlan},
		{ModeBypass, ModeBypass, ModeBypass},
	}
	for _, c := range cases {
		if got := Clamp(c.mode, c.ceiling); got != c.want {
			t.Errorf("Clamp(%v, %v) = %v, want %v", c.mode, c.ceiling, got, c.want)
		}
	}
}

// Every shift+tab press on a followed child must visibly change the effective
// mode; when the session floor makes that impossible, the press is an honest
// no-op instead of silent ceiling churn.
func TestCycleModeEveryPressChangesEffectiveMode(t *testing.T) {
	for _, parentMode := range []Mode{ModeAcceptEdits, ModeBypass, ModePlan} {
		parent := NewEngine(parentMode, nil)
		child := NewEngine(parentMode, nil)
		child.Follow(parent, ModeBypass)
		cur := child.Mode()
		for press := range 5 {
			next := child.CycleMode(false)
			if next == cur {
				t.Errorf("parent %v: press %d left effective mode at %v (dead press)", parentMode, press+1, cur)
			}
			cur = next
		}
	}

	// A read-only session floors every ceiling: the press reports the
	// unchanged mode rather than pretending to switch.
	parent := NewEngine(ModeReadOnly, nil)
	child := NewEngine(ModeReadOnly, nil)
	child.Follow(parent, ModeBypass)
	if got := child.CycleMode(false); got != ModeReadOnly {
		t.Errorf("read-only session: CycleMode = %v, want read-only no-op", got)
	}
}

// A session in plan mode is an emergency brake: a child clamped below plan
// (read-only ceiling) must still lose what plan denies. SendMessage defaults to
// CapRead, which read-only alone would allow, and it reaches a session this
// engine does not gate.
func TestPlanSessionGatesClampedChild(t *testing.T) {
	root := NewEngine(ModeBypass, nil)
	parent := NewEngine(ModePlan, nil)
	parent.Follow(root, ModePlan)
	child := NewEngine(ModeReadOnly, nil)
	child.Follow(parent, ModeReadOnly)

	if child.Mode() != ModeReadOnly {
		t.Fatalf("child mode = %v, want read-only (clamped)", child.Mode())
	}
	if d := child.Decide("SendMessage", nil); d.Allow {
		t.Error("SendMessage allowed for a child of a plan-mode session")
	}
	if d := child.Decide("Bash", json.RawMessage(`{"command":"git commit -am wip"}`)); d.Allow {
		t.Error("a mutating command allowed for a child of a plan-mode session")
	}
	// The child still grounds its own research: plan mode's point is that
	// nothing changes, not that nothing can be looked at.
	if d := child.Decide("Bash", json.RawMessage(`{"command":"git log --oneline"}`)); !d.Allow || d.NeedsConfirm {
		t.Errorf("inspection denied to a child of a plan-mode session: %+v", d)
	}
	// An allow rule doesn't buy the child what the plan session itself would
	// stop to ask about.
	child.SetRules([]Rule{{Raw: "Bash(pnpm:*)"}})
	if d := child.Decide("Bash", json.RawMessage(`{"command":"pnpm run deploy"}`)); !d.NeedsConfirm {
		t.Errorf("an allowlisted unrecognized command skipped plan's prompt: %+v", d)
	}
	child.SetRules(nil)
	// Plan's own allowances don't widen the child past its narrower mode:
	// read-only still denies edits that plan mode would permit on a plan file.
	if d := child.Decide("EditFile", json.RawMessage(`{"path":"PLAN.md"}`)); d.Allow {
		t.Error("read-only child allowed a plan-file edit that only plan mode permits")
	}
	if d := child.Decide("ReadFile", nil); !d.Allow {
		t.Errorf("ReadFile denied: %v", d.Reason)
	}

	// Leaving plan restores the child's ordinary read-only surface.
	parent.SetMode(ModeAcceptEdits)
	if d := child.Decide("SendMessage", nil); !d.Allow {
		t.Errorf("SendMessage still denied after the session left plan mode: %v", d.Reason)
	}
}

// A deny rule refuses in every mode, bypass and plan included, ahead of an allow rule for the same call, a skill grant and a remote turn's clamp.
func TestDenyRuleOutranksEveryMode(t *testing.T) {
	rules := []Rule{
		{Raw: "Bash(rm *)", Kind: KindAllow},
		{Raw: "WebFetch", Kind: KindAllow},
		{Raw: "Bash(rm *)", Kind: KindDeny},
		{Raw: "WebFetch", Kind: KindDeny},
	}
	rm := json.RawMessage(`{"command":"rm -rf build"}`)
	fetch := json.RawMessage(`{"url":"https://example.com"}`)
	for _, mode := range []Mode{ModeReadOnly, ModeAcceptEdits, ModeBypass, ModePlan, ModeAuto} {
		e := NewEngine(mode, nil)
		e.SetRules(rules)
		e.AddSkillAllowedTools([]string{"Bash(rm -rf build)"})
		for _, d := range []Decision{e.Decide("Bash", rm), e.DecideForOrigin("Bash", rm, true, ModeBypass)} {
			if d.Allow || d.NeedsConfirm || d.Reason != "Permission to use Bash with command rm -rf build has been denied." {
				t.Errorf("%s: rm = %+v", mode, d)
			}
		}
		if d := e.Decide("WebFetch", fetch); d.Allow || d.Reason != "Permission to use WebFetch has been denied." {
			t.Errorf("%s: WebFetch = %+v", mode, d)
		}
		if d := e.Decide("Bash", json.RawMessage(`{"command":"ls"}`)); !d.Allow {
			t.Errorf("%s: a command no rule names was refused: %+v", mode, d)
		}
	}
}

// An ask rule confirms in every mode that would run the call, ahead of an allow rule for it, a skill grant, bypass and a remote turn.
func TestAskRuleConfirmsInEveryModeThatRunsTheCall(t *testing.T) {
	rules := []Rule{
		{Raw: "Bash(git push *)", Kind: KindAllow},
		{Raw: "WebFetch", Kind: KindAllow},
		{Raw: "Bash(git push *)", Kind: KindAsk},
		{Raw: "WebFetch", Kind: KindAsk},
	}
	push := json.RawMessage(`{"command":"git push origin"}`)
	fetch := json.RawMessage(`{"url":"https://example.com"}`)
	for _, mode := range []Mode{ModeAcceptEdits, ModeAuto, ModeBypass} {
		e := NewEngine(mode, nil)
		e.SetRules(rules)
		e.AddSkillAllowedTools([]string{"Bash(git push origin)"})
		if d, want := e.Decide("Bash", push), (Decision{Allow: true, NeedsConfirm: true, Reason: "rule Bash(git push *) says to ask", AskRule: true}); d != want {
			t.Errorf("%s: git push = %+v, want %+v", mode, d, want)
		}
		if d := e.DecideForOrigin("Bash", push, true, ModeBypass); !d.NeedsConfirm || !d.AskRule || !strings.HasSuffix(d.Reason, "rule Bash(git push *) says to ask") {
			t.Errorf("%s: remote git push = %+v", mode, d)
		}
		if d := e.Decide("WebFetch", fetch); !d.NeedsConfirm || !d.AskRule {
			t.Errorf("%s: WebFetch = %+v", mode, d)
		}
		if d := e.Decide("Bash", json.RawMessage(`{"command":"ls"}`)); d.AskRule {
			t.Errorf("%s: a command no ask rule names asked: %+v", mode, d)
		}
	}
}

// An ask rule never turns a mode's refusal into a prompt, so a yes can't run an edit in plan or read-only mode.
func TestAskRuleKeepsTheModesRefusals(t *testing.T) {
	for _, mode := range []Mode{ModePlan, ModeReadOnly} {
		e := NewEngine(mode, nil)
		e.SetRules([]Rule{{Raw: "WriteFile", Kind: KindAsk}, {Raw: "Bash(rm *)", Kind: KindAsk}})
		for tool, args := range map[string]json.RawMessage{
			"WriteFile": json.RawMessage(`{"path":"a.go","content":"x"}`),
			"Bash":      json.RawMessage(`{"command":"rm -rf build"}`),
		} {
			if d := e.Decide(tool, args); d.Allow || d.AskRule {
				t.Errorf("%s: %s = %+v, want the mode's refusal", mode, tool, d)
			}
		}
	}
}

// A deny rule outranks an ask rule on the same call.
func TestDenyRuleOutranksAskRule(t *testing.T) {
	e := NewEngine(ModeAcceptEdits, nil)
	e.SetRules([]Rule{{Raw: "WebFetch", Kind: KindAsk}, {Raw: "WebFetch", Kind: KindDeny}})
	if d := e.Decide("WebFetch", json.RawMessage(`{"url":"https://example.com"}`)); d.Allow || d.Reason != "Permission to use WebFetch has been denied." {
		t.Errorf("WebFetch = %+v", d)
	}
}

// A confirmation the mode already asks for keeps its reason beside the ask rule's.
func TestAskRuleKeepsTheModesReason(t *testing.T) {
	e := NewEngine(ModeAcceptEdits, nil)
	e.SetRules([]Rule{{Raw: "mcp__github", Kind: KindAsk}})
	want := Decision{Allow: true, NeedsConfirm: true, Reason: "MCP tool; rule mcp__github says to ask", AskRule: true}
	if d := e.Decide("mcp__github__create_issue", json.RawMessage(`{}`)); d != want {
		t.Errorf("Decide = %+v, want %+v", d, want)
	}
}

// A child of a bypass session, which asks no one, still asks what the session's ask rules name, added mid-run included.
func TestEngineFollowTracksAskRules(t *testing.T) {
	parent := NewEngine(ModeBypass, nil)
	child := NewEngine(ModeBypass, nil)
	child.Follow(parent, ModeAcceptEdits)
	push := json.RawMessage(`{"command":"git push"}`)
	if d := child.Decide("Bash", push); d.NeedsConfirm {
		t.Fatalf("child asked before any ask rule: %+v", d)
	}
	parent.SetRules([]Rule{{Raw: "Bash(git push:*)", Kind: KindAsk}})
	if d := child.Decide("Bash", push); !d.NeedsConfirm || !d.AskRule {
		t.Fatalf("a session ask rule must reach the running child: %+v", d)
	}
}

// A followed child reads the session's deny rules at decision time, so a rule added mid-run stops it at once.
func TestEngineFollowTracksDenyRules(t *testing.T) {
	parent := NewEngine(ModeBypass, nil)
	child := NewEngine(ModeBypass, nil)
	child.Follow(parent, ModeBypass)
	push := json.RawMessage(`{"command":"git push"}`)
	if !child.Decide("Bash", push).Allow {
		t.Fatal("child refused before any deny rule")
	}
	parent.SetRules([]Rule{{Raw: "Bash(git push:*)", Kind: KindDeny}})
	if child.Decide("Bash", push).Allow {
		t.Fatal("a session deny rule must stop the running child")
	}
	if got := child.Rules(); len(got) != 1 || got[0].Kind != KindDeny {
		t.Errorf("child.Rules() = %v", got)
	}
}

func TestRulesListsAllowThenAskThenDeny(t *testing.T) {
	e := NewEngine(ModeAcceptEdits, nil)
	e.SetRules([]Rule{
		{Raw: "WebFetch", Source: SourceUser, Kind: KindDeny},
		{Raw: "Bash(git push *)", Source: SourceProject, Kind: KindAsk},
		{Raw: "ReadFile", Source: SourceCLI},
		{Raw: "Bash(ls:*)", Source: SourceLocal, Kind: KindAllow},
	})
	want := []Rule{
		{Raw: "ReadFile", Source: SourceCLI, Kind: KindAllow},
		{Raw: "Bash(ls:*)", Source: SourceLocal, Kind: KindAllow},
		{Raw: "Bash(git push *)", Source: SourceProject, Kind: KindAsk},
		{Raw: "WebFetch", Source: SourceUser, Kind: KindDeny},
	}
	if got := e.Rules(); !slices.Equal(got, want) {
		t.Errorf("Rules() = %v, want %v", got, want)
	}
}
