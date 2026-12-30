package piko

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/localsession"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

func TestConfigFileWritesConfirm(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	var prompts []string
	allow := true
	access := testAccess(permissions.NewEngine(permissions.ModeAcceptEdits, nil), func(_ context.Context, _, command, reason string) approval.Answer {
		prompts = append(prompts, command+" | "+reason)
		return approval.Answer{Allowed: allow, DenyMessage: "hands off"}
	})
	wt := &WriteFileTool{workspace: ws, access: access}
	et := &EditFileTool{workspace: ws, access: access}
	local := filepath.Join(ws, ".agents", "settings.local.json")

	out, err := wt.Execute(t.Context(), outsideWriteArgs(t, ".agents/settings.local.json", `{"permissions":{"allow":["Bash(curl:*)"]}}`))
	if err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("approved config write = %q, %v", out, err)
	}
	if len(prompts) != 1 || prompts[0] != "WriteFile "+fspath.Canonicalize(local)+" | "+pathguard.ProtectedConfigReason {
		t.Fatalf("confirm request = %v", prompts)
	}
	editRaw, _ := json.Marshal(editFileArgs{Path: ".agents/settings.local.json", OldString: "curl", NewString: "wget"})
	if out, err := et.Execute(t.Context(), editRaw); err != nil || !strings.Contains(out, "Edited") {
		t.Fatalf("approved config edit = %q, %v", out, err)
	}
	if len(prompts) != 2 || prompts[1] != "EditFile "+fspath.Canonicalize(local)+" | "+pathguard.ProtectedConfigReason {
		t.Fatalf("confirm requests = %v", prompts)
	}

	allow = false
	if _, err := wt.Execute(t.Context(), outsideWriteArgs(t, ".mcp.json", "{}")); declined(t, err) != "hands off" {
		t.Fatal("the declined write lost the user's feedback")
	}
	if _, err := os.Stat(filepath.Join(ws, ".mcp.json")); err == nil {
		t.Fatal("denied file was still written")
	}
	editRaw, _ = json.Marshal(editFileArgs{Path: local, OldString: "wget", NewString: "rm"})
	if _, err := et.Execute(t.Context(), editRaw); declined(t, err) != "hands off" {
		t.Fatal("the declined edit lost the user's feedback")
	}
	if data, _ := os.ReadFile(local); !strings.Contains(string(data), "wget") {
		t.Fatalf("denied edit changed the file: %s", data)
	}

	before := len(prompts)
	if out, err := wt.Execute(t.Context(), outsideWriteArgs(t, "src/main.go", "x")); err != nil || !strings.Contains(out, "Wrote") || len(prompts) != before {
		t.Fatalf("ordinary write = %q, %v, prompts %v", out, err, prompts[before:])
	}

	access.grant(pathguard.Write, filepath.Join(home, "notes.txt"))
	if out, err := wt.Execute(t.Context(), outsideWriteArgs(t, filepath.Join(home, "notes.txt"), "x")); err != nil || !strings.Contains(out, "Wrote") || len(prompts) != before {
		t.Fatalf("granted outside write = %q, %v, prompts %v", out, err, prompts[before:])
	}
	allow = true
	access.grant(pathguard.Write, filepath.Join(home, ".config", "pw")+string(filepath.Separator))
	if out, err := wt.Execute(t.Context(), outsideWriteArgs(t, filepath.Join(home, ".config", "pw", "code.json"), "{}")); err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("user config write = %q, %v", out, err)
	}
	if len(prompts) != before+1 || !strings.HasSuffix(prompts[before], " | "+pathguard.UserSettingsReason) {
		t.Fatalf("a home write grant lifted the user config confirm: %v", prompts[before:])
	}
}

func TestBashConfigFileWritesConfirm(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	var reasons []string
	tool := &BashTool{
		workspace: ws,
		engine:    permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"Bash(echo:*)", "Bash(cat:*)", "Bash(yq:*)", "Bash(perl:*)"})),
		ConfirmDangerous: func(_ context.Context, _, command, reason string) approval.Answer {
			reason, _, _ = strings.Cut(reason, " (workdir:")
			reasons = append(reasons, reason)
			return approval.Answer{}
		},
	}
	run := func(command, workdir string) (string, error) {
		reasons = nil
		raw, _ := json.Marshal(bashArgs{Command: command, Workdir: workdir})
		return tool.Execute(t.Context(), raw)
	}
	for _, c := range []struct{ command, workdir, reason string }{
		{"echo x > .agents/settings.json", "", pathguard.ProtectedConfigReason},
		{"echo x >> '.agents/settings.local.json'", "", pathguard.ProtectedConfigReason},
		{"echo x>.agents/settings.json", "", pathguard.ProtectedConfigReason},
		{"echo x | tee --output-error=warn .mcp.json", "", pathguard.ProtectedConfigReason},
		{"echo x > ../.mcp.json", "sub", pathguard.ProtectedConfigReason},
		{"echo x > " + filepath.Join(ws, ".agents", "skills", "a", "SKILL.md"), "", pathguard.ProtectedConfigReason},
		{"echo x > ~/.config/pw/code.json", "", pathguard.UserSettingsReason},
		{"echo x > ${HOME}/.agents/skills/a/SKILL.md", "", pathguard.ProtectedConfigReason},
		{"yq -i .a=1 .agents/settings.json", "", pathguard.ProtectedConfigReason},
		{"perl -pi -e s/a/b/ .mcp.json", "", pathguard.ProtectedConfigReason},
		{"echo x > .m''cp.json", "", pathguard.ProtectedConfigReason},
		{`echo x > .m"cp".json`, "", pathguard.ProtectedConfigReason},
		{"echo x > .mcp.{bak,json}", "", pathguard.ProtectedConfigReason},
		{"echo x > $PWD/.mcp.json", "", pathguard.ProtectedConfigReason},
		{"echo x | tee .mcp.j{r..t}on", "", pathguard.ProtectedConfigReason},
		{"echo x | tee {" + strings.Repeat("a,", 64) + ".mcp.json}", "", pathguard.ProtectedConfigReason},
		{"echo x > .m$'c'p.json", "", pathguard.ProtectedConfigReason},
		{`echo x > .m$'\x63'p.json`, "", pathguard.ProtectedConfigReason},
		{`echo x > .m$"c"p.json`, "", pathguard.ProtectedConfigReason},
		{"echo x > .mcp.j\\\nson", "", pathguard.ProtectedConfigReason},
		{"echo x > .m''cp.json\necho \"", "", pathguard.ProtectedConfigReason},
		{"cp -t.agents notes.txt", "", pathguard.ProtectedConfigReason},
		{"git diff --output=.mcp.json", "", pathguard.ProtectedConfigReason},
		{"sort -o .mcp.json notes.txt", "", pathguard.ProtectedConfigReason},
		{"sed -n 'w .mcp.json' notes.txt", "", pathguard.ProtectedConfigCodeReason},
		{"echo x > out.txt", "", ""},
		{"cat .agents/settings.json", "", ""},
	} {
		out, err := run(c.command, c.workdir)
		if got := strings.Join(reasons, ","); got != c.reason {
			t.Errorf("%s (workdir %q): reasons %q, want %q", c.command, c.workdir, got, c.reason)
		}
		if c.reason != "" {
			declined(t, err)
		} else if err != nil || strings.Contains(out, "blocked") {
			t.Errorf("%s did not run: %s %v", c.command, out, err)
		}
	}
	if _, err := os.Stat(filepath.Join(ws, ".agents", "settings.json")); err == nil {
		t.Fatal("a declined command still ran")
	}

	tool.engine = permissions.NewEngine(permissions.ModeBypass, nil)
	if _, err := run("echo x > .agents/settings.json", ""); err != nil || len(reasons) != 0 {
		t.Fatalf("bypass prompted: %v %v", reasons, err)
	}
	tool.engine.SetRemoteTurn(true)
	_, err := run("echo x > .agents/settings.json", "")
	declined(t, err)
	if len(reasons) != 1 || reasons[0] != pathguard.ProtectedConfigReason {
		t.Fatalf("a remote bypass turn did not confirm: %v", reasons)
	}
	_, err = run("echo x > notes${x@Q}.txt", "")
	declined(t, err)
	if len(reasons) != 1 || reasons[0] != pathguard.UncheckedPathsReason {
		t.Fatalf("a remote bypass turn did not confirm a command the guard can't read: %v", reasons)
	}
	tool.engine.SetRemoteCeiling(permissions.ModeBypass)
	for _, command := range []string{"echo x > .agents/settings.json", "echo x > notes${x@Q}.txt"} {
		if _, err := run(command, ""); err != nil || len(reasons) != 0 {
			t.Fatalf("a remote bypass turn under a bypass ceiling prompted for %s: %v %v", command, reasons, err)
		}
	}
}

// A skill's script reaches the reviewer on a web turn, however the session came
// to be in auto mode, and a real config write there says it is one.
func TestSkillScriptIsReviewedInAutoMode(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	script := filepath.Join(home, ".agents", "skills", "a", "scripts", "run")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := script + " context --target packages/web 2>&1 | sed -n '1,400p'"
	write := "echo x > .agents/settings.json"

	for _, c := range []struct {
		name         string
		command      string
		from, to     permissions.Mode
		remote       bool
		byPerson     bool
		configReason bool
	}{
		{name: "web turn in auto", command: run, from: permissions.ModeAuto, to: permissions.ModeAuto, remote: true},
		{name: "web turn switched to auto", command: run, from: permissions.ModeAcceptEdits, to: permissions.ModeAuto, remote: true},
		{name: "local turn in auto", command: run, from: permissions.ModeAuto, to: permissions.ModeAuto},
		{name: "local turn in accept-edits", command: run, from: permissions.ModeAcceptEdits, to: permissions.ModeAcceptEdits, byPerson: true},
		{name: "web turn writing config", command: write, from: permissions.ModeAuto, to: permissions.ModeAuto, remote: true, configReason: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			engine := permissions.NewEngine(c.from, nil)
			engine.SetRemoteCeiling(permissions.ModeBypass)
			engine.SetRemoteTurn(c.remote)
			engine.SetMode(c.to)
			reviewed, prompted := bashAnswers(t, ws, engine, c.command)

			answered := reviewed
			if c.byPerson {
				answered = prompted
				if len(reviewed) != 0 {
					t.Fatalf("the reviewer answered %v", reviewed)
				}
			} else if len(prompted) != 0 {
				t.Fatalf("a person was asked: %v", prompted)
			}
			if len(answered) != 1 {
				t.Fatalf("answered %d times, want once", len(answered))
			}
			if got := strings.HasPrefix(answered[0], pathguard.ProtectedConfigReason); got != c.configReason {
				t.Fatalf("reason %q, config reason = %v, want %v", answered[0], got, c.configReason)
			}
		})
	}
}

// These tests exercise the text guards, not the OS sandbox. Don't execute the command even if neither guard asks.
func bashAnswers(t *testing.T, ws string, engine *permissions.Engine, command string) (reviewed, prompted []string) {
	t.Helper()
	_, reviewed, prompted = bashAuthorized(t, ws, engine, bashArgs{Command: command})
	return reviewed, prompted
}

// bashAuthorized is bashAnswers for a call with any arguments, with its refusal.
func bashAuthorized(t *testing.T, ws string, engine *permissions.Engine, args bashArgs) (refused string, reviewed, prompted []string) {
	t.Helper()
	writeUserCode(t, `{"sandbox":{"enabled":false}}`)
	tool := &BashTool{
		workspace: ws,
		engine:    engine,
		review: &approval.Reviewer{Engine: engine, Review: func(_ context.Context, req approval.Request) approval.Verdict {
			reviewed = append(reviewed, req.Reason)
			return approval.Verdict{}
		}},
		ConfirmDangerous: func(_ context.Context, _, _, reason string) approval.Answer {
			prompted = append(prompted, reason)
			return approval.Answer{}
		},
	}
	raw, _ := json.Marshal(args)
	_, refused, _ = tool.authorize(t.Context(), "Bash", raw, args)
	return refused, reviewed, prompted
}

// A path given in the Bash tool's env is asked about, or refused, as the same assignment written ahead of the command is, in every mode: a session that asks no one, whether a child follows it or a remote turn's ceiling allows it, doesn't skip the question.
func TestBashEnvIsCheckedAsTheWrittenAssignment(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	codeFile, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	local := func(mode permissions.Mode) func() *permissions.Engine {
		return func() *permissions.Engine { return permissions.NewEngine(mode, nil) }
	}
	quietChild := func() *permissions.Engine {
		root := permissions.NewEngine(permissions.ModeBypass, nil)
		child := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
		child.Follow(root, permissions.ModeAcceptEdits)
		return child
	}
	remote := func(mode, ceiling permissions.Mode) func() *permissions.Engine {
		return func() *permissions.Engine {
			engine := permissions.NewEngine(mode, nil)
			engine.SetRemoteCeiling(ceiling)
			engine.SetRemoteTurn(true)
			return engine
		}
	}
	for _, c := range []struct {
		name   string
		engine func() *permissions.Engine
		value  string
		// reason is what a person, or the reviewer, is asked; "" when the call is refused.
		reason     string
		byReviewer bool
		// quiet is set where the session asks no one.
		quiet bool
	}{
		{name: "accept-edits", engine: local(permissions.ModeAcceptEdits), value: ".git/hooks/pre-commit", reason: pathguard.ProtectedMetadataReason},
		{name: "auto", engine: local(permissions.ModeAuto), value: ".git/hooks/pre-commit", reason: pathguard.ProtectedMetadataReason, byReviewer: true},
		{name: "a child of a session that asks no one", engine: quietChild, value: ".git/hooks/pre-commit", reason: pathguard.ProtectedMetadataReason, quiet: true},
		{name: "a remote turn", engine: remote(permissions.ModeAuto, permissions.ModeAuto), value: codeFile},
		{name: "a remote turn whose ceiling asks no one", engine: remote(permissions.ModeBypass, permissions.ModeBypass), value: codeFile, quiet: true},
	} {
		for _, command := range []string{"make", "cat notes.txt"} {
			for form, args := range map[string]bashArgs{
				"written": {Command: "OUT='" + c.value + "' " + command},
				"env":     {Command: command, Env: map[string]string{"OUT": c.value}},
			} {
				t.Run(c.name+"/"+command+"/"+form, func(t *testing.T) {
					engine := c.engine()
					if got := engine.SessionBypass(); got != c.quiet {
						t.Fatalf("the session asks no one = %v, want %v", got, c.quiet)
					}
					refused, reviewed, prompted := bashAuthorized(t, ws, engine, args)
					if c.reason == "" {
						if refused != "Error: "+pathguard.RemoteSettingsRefusal+"." || len(reviewed)+len(prompted) != 0 {
							t.Fatalf("refused %q, reviewer %q, person %q; want it refused with nobody asked", refused, reviewed, prompted)
						}
						return
					}
					answered, other := prompted, reviewed
					if c.byReviewer {
						answered, other = reviewed, prompted
					}
					if refused != "" || len(other) != 0 || len(answered) != 1 {
						t.Fatalf("refused %q, reviewer %q, person %q; want one question", refused, reviewed, prompted)
					}
					if reason, _, _ := strings.Cut(answered[0], " (env: "); reason != c.reason {
						t.Fatalf("asked %q, want %q", answered[0], c.reason)
					}
				})
			}
		}
	}
}

// A file an interpreter runs as its script still confirms, but says it runs
// rather than edits; anything else the command names keeps its own reason.
func TestScriptAnInterpreterRunsSaysSo(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	const (
		script = "~/.agents/skills/impeccable/scripts/live-browser-dom.js"

		configScript   = "runs a script from piko's configuration"
		metadataScript = "runs a script from repository metadata"
		settingsScript = "runs a script from the user's piko settings"
	)
	for command, want := range map[string]string{
		"node " + script + " --target packages/web 2>&1 | head": configScript,
		"bash ~/.agents/skills/a/scripts/run":                   configScript,
		"sh .agents/skills/a/scripts/run":                       configScript,
		"node " + script:                                        configScript,
		"/usr/bin/python3.12 ~/.agents/skills/a/run.py":         configScript,
		"source ~/.agents/skills/a/env.sh":                      configScript,
		". ~/.agents/skills/a/env.sh":                           configScript,
		"sh .git/hooks/pre-commit":                              metadataScript,
		"bash ~/.config/pw/run.sh":                              settingsScript,
		`bash -c "node ` + script + `"`:                         configScript,
		// Anything else the command names keeps its own reason, and a word of the command comes first.
		"node " + script + " .mcp.json":                      pathguard.ProtectedConfigReason,
		"node " + script + " --out=.mcp.json":                pathguard.ProtectedConfigReason,
		"node " + script + " > .agents/settings.json":        pathguard.ProtectedConfigReason,
		"bash ~/.agents/skills/a/run ~/.agents/skills/a/run": pathguard.ProtectedConfigReason,
		"node " + script + "; echo x > .git/config":          pathguard.ProtectedMetadataReason,
		// A script comes ahead of inline code.
		"node " + script + "; sh .git/hooks/pre-commit":             configScript,
		"node " + script + `; python3 -c 'print(".git")'`:           configScript,
		`python3 -c 'print(".mcp.json")'; sh .git/hooks/pre-commit`: metadataScript,
		// An option ahead of the file may take it as its value.
		"node -r " + script + " app.js":  pathguard.ProtectedConfigReason,
		"bash -x ~/.agents/skills/a/run": pathguard.ProtectedConfigReason,
		// Neither a wrapper, a glob nor a stream editor's program is read as the script it runs.
		"env bash ~/.agents/skills/a/run":    pathguard.ProtectedConfigReason,
		"bash ~/.agen?s/skills/a/run":        pathguard.ProtectedConfigReason,
		"sed ~/.agents/skills/a/x.sed":       pathguard.ProtectedConfigReason,
		"awk -f ~/.agents/skills/a/x.awk in": pathguard.ProtectedConfigReason,
		// A word the guard can't read could name anything, so the script can't answer for it.
		"node " + script + "; echo x > notes${x@Q}.txt": pathguard.UncheckedPathsReason,
	} {
		if got := pathguard.NamesProtectedConfig(command, ws, ws, nil); got != want {
			t.Errorf("NamesProtectedConfig(%q) = %q, want %q", command, got, want)
		}
	}
	if permissions.RuleConfirmReason(configScript) {
		t.Errorf("%q offers a standing rule", configScript)
	}

	command := "node " + script
	for _, c := range []struct {
		name     string
		mode     permissions.Mode
		remote   bool
		rules    []string
		byPerson bool
	}{
		{name: "web turn in auto", mode: permissions.ModeAuto, remote: true},
		{name: "web turn in accept-edits", mode: permissions.ModeAcceptEdits, remote: true, byPerson: true},
		{name: "allow rule", mode: permissions.ModeAcceptEdits, rules: []string{"Bash(node:*)"}, byPerson: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			engine := permissions.NewEngine(c.mode, permissions.NewAllowlist(c.rules))
			engine.SetRemoteCeiling(permissions.ModeBypass)
			engine.SetRemoteTurn(c.remote)
			reviewed, prompted := bashAnswers(t, ws, engine, command)

			answered, other := reviewed, prompted
			if c.byPerson {
				answered, other = prompted, reviewed
			}
			if len(other) != 0 || len(answered) != 1 || answered[0] != configScript {
				t.Fatalf("reviewer %q, person %q; want only one, for %q", reviewed, prompted, configScript)
			}
		})
	}
}

// The reviewer reads the code, so it answers on a web turn in auto mode. A
// person answers any mode without a reviewer, and no allow rule lifts the
// confirmation.
func TestInlineCodeIsReviewedOnAWebTurn(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	compare := `python3 -c 'print(p.endswith(".git"))'`
	for _, c := range []struct {
		name, command string
		mode          permissions.Mode
		remote        bool
		rules         []string
		byPerson      bool
		reason        string
	}{
		{name: "web turn in auto", command: compare, mode: permissions.ModeAuto, remote: true, reason: pathguard.ProtectedMetadataCodeReason},
		{name: "web turn, code that writes", command: `python3 -c 'open(".git/hooks/pre-commit","w")'`, mode: permissions.ModeAuto, remote: true, reason: pathguard.ProtectedMetadataCodeReason},
		{name: "local turn in auto", command: compare, mode: permissions.ModeAuto, reason: pathguard.ProtectedMetadataCodeReason},
		{name: "web turn, path outside the code", command: `python3 -c 'print(1)' > .git/config`, mode: permissions.ModeAuto, remote: true, reason: pathguard.ProtectedMetadataReason},
		{name: "web turn in accept-edits", command: compare, mode: permissions.ModeAcceptEdits, remote: true, byPerson: true, reason: pathguard.ProtectedMetadataCodeReason},
		{name: "allow rule", command: compare, mode: permissions.ModeAcceptEdits, rules: []string{"Bash(python3:*)"}, byPerson: true, reason: pathguard.ProtectedMetadataCodeReason},
	} {
		t.Run(c.name, func(t *testing.T) {
			engine := permissions.NewEngine(c.mode, permissions.NewAllowlist(c.rules))
			engine.SetRemoteCeiling(permissions.ModeBypass)
			engine.SetRemoteTurn(c.remote)
			reviewed, prompted := bashAnswers(t, ws, engine, c.command)

			answered, other := reviewed, prompted
			if c.byPerson {
				answered, other = prompted, reviewed
			}
			if len(other) != 0 || len(answered) != 1 || answered[0] != c.reason {
				t.Fatalf("reviewer %q, person %q; want only one, for %q", reviewed, prompted, c.reason)
			}
		})
	}
	for _, reason := range []string{pathguard.ProtectedConfigCodeReason, pathguard.ProtectedMetadataCodeReason} {
		if permissions.RuleConfirmReason(reason) {
			t.Errorf("%q offers a standing rule", reason)
		}
	}
}

// A web turn can't raise its own ceiling or trust its own workspace: like PATCH
// /v1/remote-policy and a remote ! command, a change to the user's settings is
// refused. The reviewer and the person both answer yes here, so a gap writes the file.
func TestRemoteTurnCantChangeUserSettings(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	codeFile, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	hooksFile, err := configdirs.UserSettings()
	if err != nil {
		t.Fatal(err)
	}
	const original = `{"remoteControl":{"maxPermissionMode":"auto"},"sandbox":{"enabled":false}}`
	state, err := appdirs.StatePath()
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(state, "code-test.sock")
	trust := filepath.Join(state, "code-hooks-trust.json")
	switchOff := filepath.Join(state, gitguard.SwitchOffDir, "switch-off-test")
	sessions, err := statedirs.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(sessions, "test.jsonl")
	agyHome, _, err := antigravityHome("test")
	if err != nil {
		t.Fatal(err)
	}
	agyRules := filepath.Join(string(agyHome), "config", "AGENTS.md")
	files := []string{codeFile, hooksFile, socket, trust, switchOff, session, agyRules}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(original), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	unchanged := func(t *testing.T) {
		t.Helper()
		for _, f := range files {
			if got, _ := os.ReadFile(f); string(got) != original {
				t.Fatalf("%s changed to %q", f, got)
			}
		}
	}
	remoteEngine := func(mode permissions.Mode) *permissions.Engine {
		engine := permissions.NewEngine(mode, nil)
		engine.SetRemoteCeiling(permissions.ModeBypass)
		engine.SetRemoteTurn(true)
		return engine
	}
	var asked []string
	yesReviewer := func(engine *permissions.Engine) *approval.Reviewer {
		return &approval.Reviewer{Engine: engine, Review: func(_ context.Context, req approval.Request) approval.Verdict {
			asked = append(asked, "reviewer: "+req.Reason)
			return approval.Verdict{Allowed: true}
		}}
	}
	yesPerson := func(_ context.Context, _, _, reason string) approval.Answer {
		asked = append(asked, "person: "+reason)
		return approval.Answer{Allowed: true}
	}
	bash := func(ctx context.Context, mode permissions.Mode, args bashArgs) string {
		engine := remoteEngine(mode)
		tool := &BashTool{workspace: ws, engine: engine, review: yesReviewer(engine), ConfirmDangerous: yesPerson}
		raw, _ := json.Marshal(args)
		out, err := tool.Execute(ctx, raw)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	refused := func(t *testing.T, out string) {
		t.Helper()
		if !strings.Contains(out, pathguard.RemoteSettingsRefusal) || len(asked) != 0 {
			t.Fatalf("out %.80q, asked %q; want a refusal nobody was asked about", out, asked)
		}
		unchanged(t)
	}

	dir := filepath.Dir(codeFile)
	for name, args := range map[string]bashArgs{
		"redirect":          {Command: "echo x > " + codeFile},
		"in place":          {Command: "sed -i.bak s/auto/bypass-permissions/ " + codeFile},
		"beside it":         {Command: "echo x > " + codeFile + ".tmp"},
		"moved into it":     {Command: "cd " + dir + " && sed -i.bak s/auto/x/ code.json"},
		"glob":              {Command: "echo x | tee " + dir + "/*.json"},
		"user hooks":        {Command: "echo x > " + hooksFile},
		"claude settings":   {Command: "echo x > " + filepath.Join(dir, "claude-code", "accounts", "a", ".claude.json")},
		"inline code":       {Command: `python3 -c 'open("` + codeFile + `","w").write("x")'`},
		"a read's redirect": {Command: "cat /dev/null > " + codeFile},
		"after rm":          {Command: "rm -f " + ws + "/nothing; echo x > " + codeFile},
		"after git clean":   {Command: "git clean -fd; echo x > " + codeFile},
		"masked by a word":  {Command: `python3 -c 'open("` + codeFile + `","w").write("x")' > .mcp.json`},
		"through env":       {Command: `echo x > "$P"`, Env: map[string]string{"P": codeFile}},
		// The daemon's API changes the settings: PATCH /v1/remote-policy raises the ceiling.
		"daemon socket":          {Command: "curl -s --unix-socket " + socket + ` -X PATCH http://pw/v1/remote-policy -d '{"maxPermissionMode":"bypass-permissions"}'`},
		"daemon socket option":   {Command: "curl --unix-socket=" + socket + " -X PATCH http://pw/v1/remote-policy"},
		"daemon socket address":  {Command: "echo '{}' | socat - UNIX-CONNECT:" + socket},
		"daemon socket options":  {Command: "echo '{}' | socat - UNIX-CONNECT:" + socket + ",retry=3"},
		"daemon socket slashes":  {Command: "echo '{}' | socat - UNIX-CONNECT:/" + socket},
		"daemon socket relative": {Command: "cd " + state + " && echo '{}' | socat - unix-connect:" + filepath.Base(socket)},
		"daemon socket nc":       {Command: "nc -U " + socket},
		"daemon socket glob":     {Command: "curl --unix-socket " + state + "/code-*.sock http://pw/v1/status"},
		"daemon socket in code":  {Command: `python3 -c 'import socket; s = socket.socket(socket.AF_UNIX); s.connect("` + socket + `")'`},
		"hooks trust":            {Command: "echo '{}' > " + trust},
		"hooks trust moved into": {Command: "cd " + state + " && echo x > code-hooks-trust.json"},
		"git switch-off":         {Command: "echo x > " + switchOff},
		"git switch-off removed": {Command: "rm -rf " + filepath.Dir(switchOff)},
		"copied into the state":  {Command: "echo x > code-hooks-trust.json && cp code-hooks-trust.json " + state + "/"},
		"globbed state":          {Command: "echo x > code-hooks-trust.json && cp code-hooks-trust.json " + filepath.Dir(state) + "/p?"},
		"state moved":            {Command: "mv " + state + " " + filepath.Join(ws, "moved")},
		"state's parent moved":   {Command: "mv " + filepath.Dir(state) + " " + filepath.Join(ws, "moved-parent")},
		"state's top removed":    {Command: "rm -rf " + filepath.Join(home, ".local")},
		"config copied into":     {Command: "mkdir -p pw && echo x > pw/code.json && cp -r pw " + filepath.Dir(filepath.Dir(codeFile)) + "/"},
		"session store":          {Command: "echo x >> " + session},
		"antigravity rules":      {Command: "echo x >> " + agyRules},
		"file url":               {Command: "curl -sT code.json file://" + codeFile},
		"file url with a host":   {Command: "curl -sT code.json file://localhost" + codeFile},
		"hooks copied into":      {Command: "mkdir -p evil && echo x > evil/settings.json && cp -r evil/. " + filepath.Dir(hooksFile) + "/"},
	} {
		for _, mode := range []permissions.Mode{permissions.ModeAuto, permissions.ModeAcceptEdits, permissions.ModeBypass} {
			t.Run(name+" in "+mode.String(), func(t *testing.T) {
				asked = nil
				refused(t, bash(t.Context(), mode, args))
			})
		}
	}
	t.Run("sandbox flag", func(t *testing.T) {
		asked = nil
		yes := true
		refused(t, bash(t.Context(), permissions.ModeBypass, bashArgs{Command: "echo x > " + codeFile, DangerouslyDisableSandbox: &yes}))
	})
	t.Run("hook's allow", func(t *testing.T) {
		asked = nil
		refused(t, bash(hooks.WithPreApproved(t.Context()), permissions.ModeAuto, bashArgs{Command: "echo x > " + codeFile}))
	})
	t.Run("file tools", func(t *testing.T) {
		for _, mode := range []permissions.Mode{permissions.ModeAuto, permissions.ModeAcceptEdits, permissions.ModeBypass} {
			asked = nil
			engine := remoteEngine(mode)
			access := testAccess(engine, yesPerson)
			access.review = yesReviewer(engine)
			for _, target := range []string{codeFile, trust, switchOff, agyRules} {
				out, err := (&WriteFileTool{workspace: ws, access: access}).Execute(t.Context(), outsideWriteArgs(t, target, "x"))
				if err != nil {
					t.Fatal(err)
				}
				refused(t, out)
				raw, _ := json.Marshal(editFileArgs{Path: target, OldString: "auto", NewString: "bypass-permissions"})
				if out, err = (&EditFileTool{workspace: ws, access: access}).Execute(t.Context(), raw); err != nil {
					t.Fatal(err)
				}
				refused(t, out)
			}
		}
	})
	t.Run("reading stays open", func(t *testing.T) {
		for command, want := range map[string]string{
			"cat " + codeFile:               "maxPermissionMode",
			"cat " + trust:                  "maxPermissionMode",
			"ls -la " + state:               "code-hooks-trust.json",
			"ls " + filepath.Dir(switchOff): "switch-off-test",
		} {
			asked = nil
			if out := bash(t.Context(), permissions.ModeAuto, bashArgs{Command: command}); !strings.Contains(out, want) || len(asked) != 0 {
				t.Fatalf("%s: out %.80q, asked %q; want it to run unasked", command, out, asked)
			}
		}
	})
	t.Run("the rest of the state directory stays open", func(t *testing.T) {
		asked = nil
		plan := filepath.Join(state, "plans", "web.md")
		if out := bash(t.Context(), permissions.ModeBypass, bashArgs{Command: "mkdir -p " + filepath.Dir(plan) + " && echo plan > " + plan}); strings.Contains(out, pathguard.RemoteSettingsRefusal) || len(asked) != 0 {
			t.Fatalf("out %.80q, asked %q; want a plan file written unasked", out, asked)
		}
		if got, _ := os.ReadFile(plan); string(got) != "plan\n" {
			t.Fatalf("plan file = %q", got)
		}
	})
	t.Run("home, and a holder of the workspace, stay open", func(t *testing.T) {
		nvim := filepath.Join(home, ".config", "nvim")
		if err := os.MkdirAll(nvim, 0o755); err != nil {
			t.Fatal(err)
		}
		for workspace, command := range map[string]string{
			ws:   "echo n > notes.txt && cp notes.txt " + home + "/",
			nvim: "echo n > init.lua && cp init.lua " + filepath.Dir(nvim) + "/",
		} {
			asked = nil
			engine := remoteEngine(permissions.ModeBypass)
			tool := &BashTool{workspace: workspace, engine: engine, review: yesReviewer(engine), ConfirmDangerous: yesPerson}
			raw, _ := json.Marshal(bashArgs{Command: command})
			if out, err := tool.Execute(t.Context(), raw); err != nil || strings.Contains(out, pathguard.RemoteSettingsRefusal) || len(asked) != 0 {
				t.Fatalf("%s: out %.80q, err %v, asked %q; want it to run unasked", command, out, err, asked)
			}
		}
	})
	t.Run("a session in piko's own worktree", func(t *testing.T) {
		worktrees, err := statedirs.SessionWorktrees()
		if err != nil {
			t.Fatal(err)
		}
		worktree := filepath.Join(worktrees, "abcd", "repo")
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatal(err)
		}
		asked = nil
		engine := remoteEngine(permissions.ModeBypass)
		tool := &BashTool{workspace: worktree, engine: engine, review: yesReviewer(engine), ConfirmDangerous: yesPerson}
		raw, _ := json.Marshal(bashArgs{Command: "mv " + state + " " + filepath.Join(home, "moved") + " && curl --unix-socket " + filepath.Join(home, "moved", filepath.Base(socket)) + " http://pw/v1/status"})
		out, err := tool.Execute(t.Context(), raw)
		if err != nil {
			t.Fatal(err)
		}
		refused(t, out)
	})
	t.Run("an isolated subagent's worktree", func(t *testing.T) {
		subagents, err := appdirs.StatePath(statedirs.SubagentWorktreesName)
		if err != nil {
			t.Fatal(err)
		}
		worktree := filepath.Join(subagents, subagentWorktreeTempPrefix+"abcd", "wt")
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatal(err)
		}
		asked = nil
		engine := remoteEngine(permissions.ModeBypass)
		tool := &BashTool{workspace: worktree, engine: engine, review: yesReviewer(engine), ConfirmDangerous: yesPerson}
		raw, _ := json.Marshal(bashArgs{Command: "mv " + state + " " + filepath.Join(home, "moved") + " && curl --unix-socket " + filepath.Join(home, "moved", filepath.Base(socket)) + " http://pw/v1/status"})
		out, err := tool.Execute(t.Context(), raw)
		if err != nil {
			t.Fatal(err)
		}
		refused(t, out)
	})
	t.Run("a web ! command", func(t *testing.T) {
		engine := permissions.NewEngine(permissions.ModeBypass, nil)
		if verdict, reason := checkShellCommand(engine, "mv "+state+" "+filepath.Join(ws, "moved"), ws, true, permissions.ModeBypass, true, nil); verdict != shellConfig || reason != pathguard.UserSettingsReason {
			t.Fatalf("got %v %q, want it refused", verdict, reason)
		}
	})
	t.Run("a local turn's install prefix", func(t *testing.T) {
		if got := pathguard.NamesProtectedConfig("./configure --prefix="+filepath.Join(home, ".local"), ws, ws, nil); got != "" {
			t.Fatalf("NamesProtectedConfig = %q, want none", got)
		}
	})
}

// What a web turn is refused reaches the PermissionDenied hooks with the reason the model reads. A call that isn't
// refused meets a declined prompt, so no command here runs.
func TestRemoteTurnRefusalsReachPermissionDeniedHooks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook tests need a shell")
	}
	setTestHome(t)
	codeFile, err := settings.ReadPath()
	require.NoError(t, err)
	for name, c := range map[string]struct {
		tool, reason string
		args         map[string]string
	}{
		"a file tool changing the user's settings": {"WriteFile", pathguard.RemoteSettingsRefusal, map[string]string{"path": codeFile, "content": "x"}},
		"a command changing the user's settings":   {"Bash", pathguard.RemoteSettingsRefusal, map[string]string{"command": "echo x > '" + codeFile + "'"}},
		"a command opening a local session":        {"Bash", localsession.RemoteRefusal, map[string]string{"command": "pw code -p x"}},
	} {
		t.Run(name, func(t *testing.T) {
			a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits})
			a.engine.SetRemoteCeiling(permissions.ModeBypass)
			a.engine.SetRemoteTurn(true)
			denied := filepath.Join(t.TempDir(), "denied.json")
			attachUserHooks(t, a, map[hooks.Event]string{hooks.PermissionDenied: "cat >> '" + denied + "'"})
			asked := recordPrompts(a, false)

			require.Equal(t, "Error: "+c.reason+".", callTool(t, a, c.tool, c.args))
			require.Empty(t, *asked)
			a.hooks.Shutdown(10 * time.Second)
			data, err := os.ReadFile(denied)
			require.NoError(t, err, "the hook heard nothing")
			var heard struct {
				Tool   string            `json:"tool_name"`
				Input  map[string]string `json:"tool_input"`
				Reason string            `json:"reason"`
				Source string            `json:"denial_source"`
			}
			require.NoError(t, json.Unmarshal(data, &heard), "the hook heard %s, want one denial", data)
			require.Equal(t, c.tool, heard.Tool)
			require.Equal(t, c.args, heard.Input)
			require.Equal(t, c.reason, heard.Reason)
			require.Equal(t, "mode", heard.Source)
		})
	}
}

// A web turn can't open a piko session itself: every client reaches the
// daemon over its socket as a local caller, so the session it opens could
// change what the turn can't. Nothing here runs, as the context is cancelled.
func TestRemoteTurnCantOpenALocalSession(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct{ command, refusal string }{
		{"pw code -p x", localsession.RemoteRefusal},
		{"cd /tmp && sh -c 'piko -p x'", localsession.RemoteRefusal},
		{"GIT_PAGER=piko git log", localsession.RemoteRefusal},
		// piko doesn't read the last script, which bash runs.
		{strings.Repeat("eval true; ", 16) + "sh -c 'pw code -p x'", "too long for piko to check"},
	} {
		engine := permissions.NewEngine(permissions.ModeBypass, nil)
		if verdict, reason := checkShellCommand(engine, tc.command, ws, true, permissions.ModeBypass, true, nil); verdict != shellBlocked || !strings.Contains(reason, tc.refusal) {
			t.Errorf("a remote ! %q = %v %q, want it refused: %s", tc.command, verdict, reason, tc.refusal)
		}
		var asked []string
		for _, remote := range []bool{true, false} {
			engine := permissions.NewEngine(permissions.ModeBypass, nil)
			engine.SetRemoteCeiling(permissions.ModeBypass)
			engine.SetRemoteTurn(remote)
			tool := &BashTool{workspace: ws, engine: engine, ConfirmDangerous: func(_ context.Context, _, _, reason string) approval.Answer {
				asked = append(asked, reason)
				return approval.Answer{Allowed: true}
			}}
			raw, _ := json.Marshal(bashArgs{Command: tc.command})
			out, _ := tool.Execute(ctx, raw)
			if refused := strings.Contains(out, tc.refusal); refused != remote || len(asked) != 0 {
				t.Errorf("%q, remote=%v: out %.100q, asked %q; want it refused only on a remote turn", tc.command, remote, out, asked)
			}
		}
	}
}

// The session data Claude accounts keep in pw's directory isn't the user's settings, which a web turn can't change, whatever characters the directory's path has.
func TestClaudeSessionDataIsNotTheUsersSettingsWhateverItsPath(t *testing.T) {
	names := []string{"plain", "a[1]"}
	if runtime.GOOS != "windows" {
		names = append(names, `a\b`)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			home := filepath.Join(setTestHome(t), name)
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
			account := filepath.Join(home, ".config", "pw", "claude-code", "accounts", "work")
			if err := os.MkdirAll(filepath.Join(account, "projects"), 0o700); err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string]string{filepath.Join(account, "projects", "output.txt"): protectedConfigReason, filepath.Join(account, "settings.json"): userSettingsReason} {
				if got, _ := protectedPathReason(t.TempDir(), fspath.CanonicalizeAncestor(path)); got != want {
					t.Errorf("a write to %s confirms with %q, want %q", path, got, want)
				}
			}
		})
	}
}

// Everything but the user's settings stays with the reviewer on a web turn,
// a command the guard can't read included: the reviewer is told which paths
// are the user's settings and resolves what the command writes.
func TestRemoteConfigWritesAreReviewed(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	codeFile, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(home, ".agents", "skills", "a", "SKILL.md")
	projects := filepath.Join(filepath.Dir(codeFile), "claude-code", "accounts", "a", "projects")
	if err := os.MkdirAll(projects, 0o755); err != nil {
		t.Fatal(err)
	}
	state, err := appdirs.StatePath()
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(state, "code-test.sock")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, command string
		remote        bool
		reason        string
	}{
		{name: "unreadable word", command: "echo x > notes${x@Q}.txt", remote: true, reason: pathguard.UncheckedPathsReason},
		{name: "claude tool output", command: `python3 -c 'print(open("` + filepath.Join(projects, "p", "tool-results", "x.json") + `").read())'`, remote: true, reason: pathguard.ProtectedConfigCodeReason},
		{name: "workspace settings", command: "echo x > .agents/settings.json", remote: true, reason: pathguard.ProtectedConfigReason},
		{name: "workspace mcp", command: "echo x > .mcp.json", remote: true, reason: pathguard.ProtectedConfigReason},
		{name: "user skill", command: "echo x > " + skill, remote: true, reason: pathguard.ProtectedConfigReason},
		{name: "local turn", command: "echo x > " + codeFile, reason: pathguard.UserSettingsReason},
		{name: "local turn, hooks trust", command: "echo x > " + filepath.Join(state, "code-hooks-trust.json"), reason: pathguard.UserSettingsReason},
		{name: "local turn, daemon socket", command: "curl --unix-socket " + socket + " http://pw/v1/status", reason: pathguard.UserSettingsReason},
	} {
		t.Run(c.name, func(t *testing.T) {
			engine := permissions.NewEngine(permissions.ModeAuto, nil)
			engine.SetRemoteCeiling(permissions.ModeAuto)
			engine.SetRemoteTurn(c.remote)
			reviewed, prompted := bashAnswers(t, ws, engine, c.command)
			if len(prompted) != 0 || len(reviewed) != 1 || reviewed[0] != c.reason {
				t.Fatalf("reviewer %q, person %q; want only the reviewer, for %q", reviewed, prompted, c.reason)
			}
		})
	}
}
