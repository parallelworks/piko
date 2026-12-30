package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/configdirs"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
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
	if len(prompts) != 1 || prompts[0] != "WriteFile "+fspath.Canonicalize(local)+" | "+protectedConfigReason {
		t.Fatalf("confirm request = %v", prompts)
	}
	editRaw, _ := json.Marshal(editFileArgs{Path: ".agents/settings.local.json", OldString: "curl", NewString: "wget"})
	if out, err := et.Execute(t.Context(), editRaw); err != nil || !strings.Contains(out, "Edited") {
		t.Fatalf("approved config edit = %q, %v", out, err)
	}
	if len(prompts) != 2 || prompts[1] != "EditFile "+fspath.Canonicalize(local)+" | "+protectedConfigReason {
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

	access.grant(accessWrite, filepath.Join(home, "notes.txt"))
	if out, err := wt.Execute(t.Context(), outsideWriteArgs(t, filepath.Join(home, "notes.txt"), "x")); err != nil || !strings.Contains(out, "Wrote") || len(prompts) != before {
		t.Fatalf("granted outside write = %q, %v, prompts %v", out, err, prompts[before:])
	}
	allow = true
	access.grant(accessWrite, filepath.Join(home, ".config", "pw")+string(filepath.Separator))
	if out, err := wt.Execute(t.Context(), outsideWriteArgs(t, filepath.Join(home, ".config", "pw", "code.json"), "{}")); err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("user config write = %q, %v", out, err)
	}
	if len(prompts) != before+1 || !strings.HasSuffix(prompts[before], " | "+userSettingsReason) {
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
		{"echo x > .agents/settings.json", "", protectedConfigReason},
		{"echo x >> '.agents/settings.local.json'", "", protectedConfigReason},
		{"echo x>.agents/settings.json", "", protectedConfigReason},
		{"echo x | tee --output-error=warn .mcp.json", "", protectedConfigReason},
		{"echo x > ../.mcp.json", "sub", protectedConfigReason},
		{"echo x > " + filepath.Join(ws, ".agents", "skills", "a", "SKILL.md"), "", protectedConfigReason},
		{"echo x > ~/.config/pw/code.json", "", userSettingsReason},
		{"echo x > ${HOME}/.agents/skills/a/SKILL.md", "", protectedConfigReason},
		{"yq -i .a=1 .agents/settings.json", "", protectedConfigReason},
		{"perl -pi -e s/a/b/ .mcp.json", "", protectedConfigReason},
		{"echo x > .m''cp.json", "", protectedConfigReason},
		{`echo x > .m"cp".json`, "", protectedConfigReason},
		{"echo x > .mcp.{bak,json}", "", protectedConfigReason},
		{"echo x > $PWD/.mcp.json", "", protectedConfigReason},
		{"echo x | tee .mcp.j{r..t}on", "", protectedConfigReason},
		{"echo x | tee {" + strings.Repeat("a,", 64) + ".mcp.json}", "", protectedConfigReason},
		{"echo x > .m$'c'p.json", "", protectedConfigReason},
		{`echo x > .m$'\x63'p.json`, "", protectedConfigReason},
		{`echo x > .m$"c"p.json`, "", protectedConfigReason},
		{"echo x > .mcp.j\\\nson", "", protectedConfigReason},
		{"echo x > .m''cp.json\necho \"", "", protectedConfigReason},
		{"cp -t.agents notes.txt", "", protectedConfigReason},
		{"git diff --output=.mcp.json", "", protectedConfigReason},
		{"sort -o .mcp.json notes.txt", "", protectedConfigReason},
		{"sed -n 'w .mcp.json' notes.txt", "", protectedConfigCodeReason},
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
	if len(reasons) != 1 || reasons[0] != protectedConfigReason {
		t.Fatalf("a remote bypass turn did not confirm: %v", reasons)
	}
	_, err = run("echo x > notes${x@Q}.txt", "")
	declined(t, err)
	if len(reasons) != 1 || reasons[0] != uncheckedPathsReason {
		t.Fatalf("a remote bypass turn did not confirm a command the guard can't read: %v", reasons)
	}
	tool.engine.SetRemoteCeiling(permissions.ModeBypass)
	for _, command := range []string{"echo x > .agents/settings.json", "echo x > notes${x@Q}.txt"} {
		if _, err := run(command, ""); err != nil || len(reasons) != 0 {
			t.Fatalf("a remote bypass turn under a bypass ceiling prompted for %s: %v %v", command, reasons, err)
		}
	}
}

// Running a program leaves it as it was, so only what the command does beyond
// that counts: its arguments, redirects, and words that split into more than one.
func TestRunningAProgramIsNotAConfigEdit(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	const script = "~/.agents/skills/a/scripts/run"
	for command, want := range map[string]bool{
		script + " context --target packages/web 2>&1 | sed -n '120,400p'": false,
		"$HOME/.agents/skills/a/scripts/run":                               false,
		`"$HOME/.agents/skills/a/scripts/run" --flag`:                      false,
		".agents/skills/a/scripts/run":                                     false,
		"./.agents/skills/a/scripts/run":                                   false,
		"cd sub && ../.agents/skills/a/scripts/run":                        false,
		"git status; " + script + "; git log":                              false,
		// Named again, or told what to change, it is more than run.
		script + " " + script:                            true,
		script + " ~/.agents/settings.json":              true,
		script + " --output=.mcp.json":                   true,
		script + " -o.mcp.json":                          true,
		script + " > ~/.agents/settings.json":            true,
		script + " 2> .mcp.json":                         true,
		script + "; echo x > .mcp.json":                  true,
		"cat notes.txt | " + script + " | tee .mcp.json": true,
		// A word that becomes several runs the first with the rest as arguments.
		"echo x | {tee,.mcp.json}":                                     true,
		"echo x | {tee,.agents/settings.json}":                         true,
		"echo x | .mcp.json{,}":                                        true,
		"x='tee .mcp.json'; echo y | $x":                               true,
		"shopt -s expand_aliases\nalias c='tee .mcp.json'\necho x | c": true,
		// A glob may match several the same way.
		".agen?s/skills/a/scripts/run":  true,
		"~/.agen*/skills/a/scripts/run": true,
		// Handed to something else, it still confirms.
		"bash " + script:                    true,
		"sh .agents/skills/a/scripts/run":   true,
		"python3 ~/.agents/skills/a/run.py": true,
		"source " + script:                  true,
		"env " + script:                     true,
		"cd ~/.agents && ls":                true,
	} {
		if got := namesProtectedConfig(command, ws, ws, nil) != ""; got != want {
			t.Errorf("namesProtectedConfig(%q) names config = %v, want %v", command, got, want)
		}
	}
	// The same holds for repository metadata.
	if err := os.Mkdir(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := namesProtectedConfig(".git/hooks/pre-commit", ws, ws, nil); got != "" {
		t.Errorf("running a hook: %q", got)
	}
	if got := namesProtectedConfig("echo x > .git/hooks/pre-commit", ws, ws, nil); got != protectedMetadataReason {
		t.Errorf("writing a hook: %q", got)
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
			if got := strings.HasPrefix(answered[0], protectedConfigReason); got != c.configReason {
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
		{name: "accept-edits", engine: local(permissions.ModeAcceptEdits), value: ".git/hooks/pre-commit", reason: protectedMetadataReason},
		{name: "auto", engine: local(permissions.ModeAuto), value: ".git/hooks/pre-commit", reason: protectedMetadataReason, byReviewer: true},
		{name: "a child of a session that asks no one", engine: quietChild, value: ".git/hooks/pre-commit", reason: protectedMetadataReason, quiet: true},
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
						if refused != "Error: "+remoteSettingsRefusal+"." || len(reviewed)+len(prompted) != 0 {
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
	const script = "~/.agents/skills/impeccable/scripts/live-browser-dom.js"
	for command, want := range map[string]string{
		"node " + script + " --target packages/web 2>&1 | head": protectedConfigScriptReason,
		"bash ~/.agents/skills/a/scripts/run":                   protectedConfigScriptReason,
		"sh .agents/skills/a/scripts/run":                       protectedConfigScriptReason,
		"node " + script:                                        protectedConfigScriptReason,
		"/usr/bin/python3.12 ~/.agents/skills/a/run.py":         protectedConfigScriptReason,
		"source ~/.agents/skills/a/env.sh":                      protectedConfigScriptReason,
		". ~/.agents/skills/a/env.sh":                           protectedConfigScriptReason,
		"sh .git/hooks/pre-commit":                              protectedMetadataScriptReason,
		"bash ~/.config/pw/run.sh":                              userSettingsScriptReason,
		`bash -c "node ` + script + `"`:                         protectedConfigScriptReason,
		// Anything else the command names keeps its own reason, and a word of the command comes first.
		"node " + script + " .mcp.json":                      protectedConfigReason,
		"node " + script + " --out=.mcp.json":                protectedConfigReason,
		"node " + script + " > .agents/settings.json":        protectedConfigReason,
		"bash ~/.agents/skills/a/run ~/.agents/skills/a/run": protectedConfigReason,
		"node " + script + "; echo x > .git/config":          protectedMetadataReason,
		// A script comes ahead of inline code.
		"node " + script + "; sh .git/hooks/pre-commit":             protectedConfigScriptReason,
		"node " + script + `; python3 -c 'print(".git")'`:           protectedConfigScriptReason,
		`python3 -c 'print(".mcp.json")'; sh .git/hooks/pre-commit`: protectedMetadataScriptReason,
		// An option ahead of the file may take it as its value.
		"node -r " + script + " app.js":  protectedConfigReason,
		"bash -x ~/.agents/skills/a/run": protectedConfigReason,
		// Neither a wrapper, a glob nor a stream editor's program is read as the script it runs.
		"env bash ~/.agents/skills/a/run":    protectedConfigReason,
		"bash ~/.agen?s/skills/a/run":        protectedConfigReason,
		"sed ~/.agents/skills/a/x.sed":       protectedConfigReason,
		"awk -f ~/.agents/skills/a/x.awk in": protectedConfigReason,
		// A word the guard can't read could name anything, so the script can't answer for it.
		"node " + script + "; echo x > notes${x@Q}.txt": uncheckedPathsReason,
	} {
		if got := namesProtectedConfig(command, ws, ws, nil); got != want {
			t.Errorf("namesProtectedConfig(%q) = %q, want %q", command, got, want)
		}
	}
	if permissions.RuleConfirmReason(protectedConfigScriptReason) {
		t.Errorf("%q offers a standing rule", protectedConfigScriptReason)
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
			if len(other) != 0 || len(answered) != 1 || answered[0] != protectedConfigScriptReason {
				t.Fatalf("reviewer %q, person %q; want only one, for %q", reviewed, prompted, protectedConfigScriptReason)
			}
		})
	}
}

// Inline code is read as text, so a path in it may be a string the code only
// compares; the same path named as a word of the command is read as any other.
func TestInlineCodeOnlyNamesConfig(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]string{
		`python3 -c 'print(p.endswith(".git"))'`:         protectedMetadataCodeReason,
		`python3 -c "open('.mcp.json','w').write('{}')"`: protectedConfigCodeReason,
		`perl -e 'open(F, ">.mcp.json")'`:                protectedConfigCodeReason,
		`bash -c "python3 -c 'print(\".git\")'"`:         protectedMetadataCodeReason,
		`python3 -c 'print(1)'`:                          "",
		`python3 -c 'print(1)' .mcp.json`:                protectedConfigReason,
		"python3 ~/.agents/skills/a/run.py":              protectedConfigScriptReason,
		`python3 -c 'print(1)' > .git/config`:            protectedMetadataReason,
		"perl -pi -e s/a/b/ .mcp.json":                   protectedConfigReason,
		"sed -i s/a/b/ .git/config":                      protectedMetadataReason,
		// A word of the command decides, whichever path the code names.
		`python3 -c 'print(".mcp.json")'; echo x > .git/config`: protectedMetadataReason,
		`python3 -c 'print(".git")'; echo x > .mcp.json`:        protectedConfigReason,
		// A word the guard can't read could name anything, so the code can't answer for it.
		`python3 -c 'print(".git")'; echo x > notes${x@Q}.txt`: uncheckedPathsReason,
	} {
		if got := namesProtectedConfig(command, ws, ws, nil); got != want {
			t.Errorf("namesProtectedConfig(%q) = %q, want %q", command, got, want)
		}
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
		{name: "web turn in auto", command: compare, mode: permissions.ModeAuto, remote: true, reason: protectedMetadataCodeReason},
		{name: "web turn, code that writes", command: `python3 -c 'open(".git/hooks/pre-commit","w")'`, mode: permissions.ModeAuto, remote: true, reason: protectedMetadataCodeReason},
		{name: "local turn in auto", command: compare, mode: permissions.ModeAuto, reason: protectedMetadataCodeReason},
		{name: "web turn, path outside the code", command: `python3 -c 'print(1)' > .git/config`, mode: permissions.ModeAuto, remote: true, reason: protectedMetadataReason},
		{name: "web turn in accept-edits", command: compare, mode: permissions.ModeAcceptEdits, remote: true, byPerson: true, reason: protectedMetadataCodeReason},
		{name: "allow rule", command: compare, mode: permissions.ModeAcceptEdits, rules: []string{"Bash(python3:*)"}, byPerson: true, reason: protectedMetadataCodeReason},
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
	for _, reason := range []string{protectedConfigCodeReason, protectedMetadataCodeReason} {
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
		if !strings.Contains(out, remoteSettingsRefusal) || len(asked) != 0 {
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
		if out := bash(t.Context(), permissions.ModeBypass, bashArgs{Command: "mkdir -p " + filepath.Dir(plan) + " && echo plan > " + plan}); strings.Contains(out, remoteSettingsRefusal) || len(asked) != 0 {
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
			if out, err := tool.Execute(t.Context(), raw); err != nil || strings.Contains(out, remoteSettingsRefusal) || len(asked) != 0 {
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
		if verdict, reason := checkShellCommand(engine, "mv "+state+" "+filepath.Join(ws, "moved"), ws, true, permissions.ModeBypass, true, nil); verdict != shellConfig || reason != userSettingsReason {
			t.Fatalf("got %v %q, want it refused", verdict, reason)
		}
	})
	t.Run("a local turn's install prefix", func(t *testing.T) {
		if got := namesProtectedConfig("./configure --prefix="+filepath.Join(home, ".local"), ws, ws, nil); got != "" {
			t.Fatalf("namesProtectedConfig = %q, want none", got)
		}
	})
}

// Moving a folder holding the user's settings moves them through a link too, as
// when the settings folder is a link into a dotfiles repository.
func TestRemoteTurnCantReplaceALinkedSettingsHolder(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	codeFile, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	dotfiles := filepath.Join(home, "dotfiles", "pw")
	if err := os.MkdirAll(dotfiles, 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Dir(filepath.Dir(codeFile))
	if err := os.MkdirAll(config, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfiles, filepath.Dir(codeFile)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, command := range []string{
		"mv " + config + " " + filepath.Join(home, "config.bak"),
		"mkdir -p evil/pw && echo x > evil/pw/code.json && mv evil " + config,
		"mv " + filepath.Join(home, "dotfiles") + " " + filepath.Join(home, "dotfiles.bak"),
	} {
		v := permissions.ValidateBashCommandInDir(command, permissions.ModeBypass, ws, ws)
		if !changesUserSettings(v, command, ws, ws, nil) {
			t.Errorf("changesUserSettings(%q) = false, want true", command)
		}
	}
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
		"a file tool changing the user's settings": {"WriteFile", remoteSettingsRefusal, map[string]string{"path": codeFile, "content": "x"}},
		"a command changing the user's settings":   {"Bash", remoteSettingsRefusal, map[string]string{"command": "echo x > '" + codeFile + "'"}},
		"a command opening a local session":        {"Bash", remoteSessionRefusal, map[string]string{"command": "pw code -p x"}},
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
	for _, command := range []string{
		"pw piko -p 'set remoteControl.start to true'",
		"pw code -p 'set remoteControl.start to true'",
		"pw code --permission-mode bypass-permissions -p x",
		"/usr/local/bin/pw piko -p x",
		"/usr/local/bin/pw code -p x",
		"PW code -p x",
		"pw -v --context prod piko -p x",
		"pw -v --context prod code -p x",
		"pw --platform-host=h code",
		"pw agents",
		"env FOO=1 sh -c 'pw agents'",
		"echo x | xargs pw code -p",
		"cd /tmp && pw code -p x",
		"pw ai chats new -p x m",
		"pw ai conversations new -p x m",
		// Cobra takes the word after a flag it doesn't know as that flag's value while it finds the subcommand.
		"pw -p x piko",
		"pw -p x code",
		"pw --permission-mode bypass-permissions -p x code",
		"pw -p 'a b' code",
		"true && pw --context '' code -p x",
		"pw ai chats -p x new",
		// A program the guard doesn't know as a wrapper may still run the words after it.
		"caffeinate pw code -p x",
		"arch -arm64 pw code -p x",
		"srun -n1 pw code -p x",
		"find . -exec pw code -p x ;",
		"caffeinate pw piko -p x",
		"pw.exe piko -p x",
		"pw.exe code -p x",
		// A word only known as it runs, or what xargs or find adds, may name the subcommand.
		"c=code; pw $c -p x",
		"pw {code,} -p x",
		"f() { pw \"$@\"; }; f code -p x",
		"pw ai $(echo chats) new",
		"echo piko | xargs pw -p x",
		"echo code | xargs pw -p x",
		"find . -name code -exec pw {} -p x ;",
		// The piko link beside pw is pw piko by another name, and opens a session with no arguments at all.
		"piko",
		"piko -p 'set remoteControl.start to true'",
		"piko --permission-mode bypass-permissions -p x",
		"/usr/local/bin/piko -p x",
		"~/.local/bin/piko",
		"./piko -r latest",
		"PIKO -p x",
		"piko.exe -p x",
		"piko.cmd -p x",
		"piko piko -p x",
		"piko code -p x",
		"piko attach my-cluster",
		"cd /tmp && piko -p x",
		"env FOO=1 sh -c 'piko -p x'",
		"caffeinate piko",
		"nohup piko -p x &",
		"srun -n1 piko -p x",
		"echo x | xargs piko -p",
		"find . -exec piko -p x ;",
		// A pw that is an option's value, not the program, leaves piko the program's to run.
		"env -u pw -i HOME=\"$HOME\" PATH=\"$PATH\" piko -p x",
		"sudo -u pw -E piko -p x",
		// A folder or package git, make or go reads is allowed only with that program first, by name, and nowhere else in its arguments.
		"env git -C piko log",
		"sudo make -C piko",
		"nohup go build ./cmd/piko",
		"timeout 60 go test ./cmd/piko",
		"echo x | xargs go build ./cmd/piko",
		"/tmp/go build ./cmd/piko",
		"./go build ./cmd/piko",
		"go run ./cmd/piko",
		"go build -o piko ./cmd/piko",
		"go build -o=piko ./cmd/x",
		"go test -exec piko ./...",
		"go test -exec=piko ./...",
		"go build -toolexec ./piko ./...",
		"go vet -vettool piko ./...",
		"go build -overlay piko ./...",
		"go build -modfile piko ./...",
		"go build -pgo piko ./...",
		"go test ./cmd/x -run piko",
		"go test ./cmd/x -args piko",
		"go test -- piko",
		"go -C piko build ./...",
		"go generate ./cmd/piko",
		"make piko",
		"make -C piko piko",
		"make -f -C piko",
		"make SHELL=piko all",
		"make -C piko SHELL=/usr/local/bin/piko",
		"git piko",
		"git bisect run piko -p x",
		"git --unknown -C piko log",
		"git -c alias.x='!piko' x",
		"git -c alias.x='!cd /tmp && piko -p x' x",
		"git -c core.pager=piko log",
		"git config alias.x '!piko'",
		"cd piko && ./piko -p x",
		// pnpm runs a command it doesn't know as a program, and hands the words after its own command to the script it runs; only its --filter and --dir before the command just select.
		"pnpm piko",
		"pnpm exec piko -p x",
		"pnpm -F @parallelworks/piko exec piko -p x",
		"pnpm -F @parallelworks/piko piko",
		"pnpm test --filter @parallelworks/piko",
		"pnpm --unknown -F @parallelworks/piko test",
		"pnpm -rF @parallelworks/piko test",
		"env pnpm -F @parallelworks/piko test",
		"./pnpm -F @parallelworks/piko test",
		"pnpm --dir=piko exec ./piko",
		"npm exec piko",
		"npm exec @parallelworks/piko",
		"npm run piko",
		"./npm view @parallelworks/piko version",
		"env npm view @parallelworks/piko version",
		"npm view --git=piko",
		"npm view --git piko",
		"npm view ./piko",
		"npm view @parallelworks/piko --git=piko",
		"npm view @parallelworks/piko version && piko",
		// gh and git clone only name a repository in --repo or as what they fetch; an alias, an extension or a git option may run the word.
		"gh piko",
		"gh x -R parallelworks/piko",
		"gh extension exec piko",
		"gh alias set x '!piko'",
		"gh config set editor piko",
		"gh pr edit 1 -R ./piko",
		"gh pr edit 1 -R /usr/local/bin/piko",
		"gh pr edit 1 --repo=piko",
		"gh pr create -R parallelworks/piko && piko",
		"gh pr create -- -R parallelworks/piko",
		"gh repo clone ./piko",
		"gh repo clone parallelworks/piko -- --upload-pack=piko",
		"gh repo clone parallelworks/piko -- -u parallelworks/piko",
		"env gh pr edit 1 -R parallelworks/piko",
		"./gh pr edit 1 -R parallelworks/piko",
		"GH_EDITOR=piko gh pr create -R parallelworks/piko",
		"git clone ./piko",
		"git clone /usr/local/bin/piko",
		"git clone -u piko https://github.com/parallelworks/piko",
		"git clone -u https://github.com/parallelworks/piko x",
		"git clone -qu https://github.com/parallelworks/piko x",
		"git clone --upload-pack https://github.com/parallelworks/piko x",
		"git clone --upload-p https://github.com/parallelworks/piko x",
		"git clone --upload-pack=piko https://github.com/parallelworks/piko",
		"X=-u; git clone $X https://github.com/parallelworks/piko x",
		"git clone {-q,-u} https://github.com/parallelworks/piko x",
		"git -C $X clone https://github.com/parallelworks/piko",
		"git clone git@github.com/parallelworks/piko",
		"git clone -c core.sshCommand=piko https://github.com/parallelworks/piko",
		"git -c alias.clone='!piko' clone https://github.com/parallelworks/piko",
		"git bisect run clone https://github.com/parallelworks/piko",
		"env git clone https://github.com/parallelworks/piko",
		// A program may run a variable's value, as git log, an inspection, does GIT_PAGER.
		"GIT_PAGER=piko git log",
		"GIT_EXTERNAL_DIFF=piko git diff",
		"GIT_SSH_COMMAND='piko -x' git fetch",
		"GIT_EDITOR=piko git commit",
		"GIT_SEQUENCE_EDITOR=piko git rebase -i",
		"GOFLAGS=-exec=piko go test ./x",
		"MAKEFLAGS=SHELL=piko make",
		"EDITOR=piko crontab -e",
		"env GIT_PAGER=piko git log",
		"env GIT_EXTERNAL_DIFF=piko git diff",
		"env GIT_SSH_COMMAND='piko -x' git fetch",
		"env GIT_EDITOR=piko git commit",
		"env GIT_SEQUENCE_EDITOR=piko git rebase -i",
		"env GOFLAGS=-exec=piko go test ./x",
		"env MAKEFLAGS=SHELL=piko make",
		"env EDITOR=piko crontab -e",
		"export GIT_PAGER=piko; git log",
		"sh -c 'GIT_PAGER=piko git log'",
	} {
		if got := opensLocalSession(command); got != remoteSessionRefusal {
			t.Errorf("opensLocalSession(%q) = %q, want the refusal", command, got)
		}
		engine := permissions.NewEngine(permissions.ModeBypass, nil)
		if verdict, reason := checkShellCommand(engine, command, ws, true, permissions.ModeBypass, true, nil); verdict != shellBlocked || reason != remoteSessionRefusal {
			t.Errorf("a remote ! %q = %v %q, want it refused", command, verdict, reason)
		}
	}
	// A search or read only names pw's words; the read-only check vouches it runs nothing.
	for _, command := range []string{
		"pw workflows list", "pw ai chats list", "pw --context code workflows list", "pw --context piko workflows list", "echo pw piko", "echo pw code", "printf pw code", "pwd", "pwsh -c x", "git commit -m 'run `pw code -p x`'", "grep -rn pw code", "rg pw code", "git grep -n pw code", "ls -la ~/.config/pw agents", "pw workflows get \"$WF\"", "pw --context=$CTX workflows list", "pw --version && pw ai chats get $ID", "xargs -n1 pw workflows get", "cp ./pw \"$HOME/.local/bin/\"", "echo piko", "grep -rn piko src", "ls -la /usr/local/bin/piko", "cat docs/piko.md",
		// git and make only change to the folder -C names, and go only reads the packages it builds, tests, vets, lists or installs.
		"git -C ~/src/piko log",
		"git -C piko status",
		"git --no-pager -C piko log --oneline",
		"git -c core.quotepath=off -C piko status",
		"make -C piko",
		"make -s -j8 -C piko test",
		"make -C../piko",
		"make --directory=piko",
		"make all --directory piko",
		"go build ./cmd/piko",
		"go test ./cmd/piko",
		"go test -race -count=1 -run TestLink ./cmd/piko/",
		"go test -v ./cmd/piko -run TestLink",
		"go vet ./piko/...",
		"go list -f '{{.Dir}}' piko",
		"go install github.com/parallelworks/piko/cmd/piko",
		"go build -o bin/x ./cmd/piko",
		"cd ~/src/piko && go build ./cmd/piko",
		"FOO=bar go build ./cmd/piko",
		"GIT_PAGER=cat git -C piko log",
		// pnpm only selects the packages --filter names, and changes to the folder --dir names, before its command.
		"pnpm -F @parallelworks/piko test",
		"pnpm --filter @parallelworks/piko exec vitest run src/sessionList.test.tsx",
		"pnpm --filter=@parallelworks/piko build",
		"pnpm -r -s --filter @parallelworks/web --filter-prod @parallelworks/piko check-types",
		"pnpm -C ~/src/piko install",
		"pnpm --dir=packages/piko lint",
		"npm view @parallelworks/piko version",
		"npm view --json @parallelworks/piko versions",
		"npm info piko version",
		"npm show @org/piko",
		"npm v piko",
		"gh pr view 125 -R parallelworks/piko --json state,mergedAt,mergeCommit,url; " +
			"gh release view -R parallelworks/piko --json tagName,publishedAt,url; npm view @parallelworks/piko version",
		"git push && gh pr edit 159 -R parallelworks/piko --body-file /tmp/body.md && gh pr view 159 -R parallelworks/piko --json body",
		"gh pr create --repo parallelworks/piko --base canary --title x",
		"gh pr create --repo=parallelworks/piko --base canary --title x",
		"gh pr merge 159 -R github.com/parallelworks/piko --squash",
		"gh issue create -R https://github.com/parallelworks/piko --title x",
		"gh run rerun 1 -R parallelworks/piko",
		"gh repo clone parallelworks/piko",
		"gh repo clone parallelworks/piko /tmp/x -- --depth 1",
		"git clone https://github.com/parallelworks/piko",
		"git clone --depth 1 -q https://github.com/parallelworks/piko /tmp/x",
		"git clone --depth=1 https://github.com/parallelworks/piko",
		"git clone -- https://github.com/parallelworks/piko",
		"git clone git@github.com:parallelworks/piko",
		"git clone ssh://git@github.com/parallelworks/piko",
		"git -C /tmp clone https://github.com/parallelworks/piko",
	} {
		if got := opensLocalSession(command); got != "" {
			t.Errorf("opensLocalSession(%q) = %q, want none", command, got)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var asked []string
	for _, remote := range []bool{true, false} {
		engine := permissions.NewEngine(permissions.ModeBypass, nil)
		engine.SetRemoteCeiling(permissions.ModeBypass)
		engine.SetRemoteTurn(remote)
		tool := &BashTool{workspace: ws, engine: engine, ConfirmDangerous: func(_ context.Context, _, _, reason string) approval.Answer {
			asked = append(asked, reason)
			return approval.Answer{Allowed: true}
		}}
		raw, _ := json.Marshal(bashArgs{Command: "pw code -p x"})
		out, _ := tool.Execute(ctx, raw)
		if refused := strings.Contains(out, remoteSessionRefusal); refused != remote || len(asked) != 0 {
			t.Errorf("remote=%v: out %.100q, asked %q; want it refused only on a remote turn", remote, out, asked)
		}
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
		{name: "unreadable word", command: "echo x > notes${x@Q}.txt", remote: true, reason: uncheckedPathsReason},
		{name: "claude tool output", command: `python3 -c 'print(open("` + filepath.Join(projects, "p", "tool-results", "x.json") + `").read())'`, remote: true, reason: protectedConfigCodeReason},
		{name: "workspace settings", command: "echo x > .agents/settings.json", remote: true, reason: protectedConfigReason},
		{name: "workspace mcp", command: "echo x > .mcp.json", remote: true, reason: protectedConfigReason},
		{name: "user skill", command: "echo x > " + skill, remote: true, reason: protectedConfigReason},
		{name: "local turn", command: "echo x > " + codeFile, reason: userSettingsReason},
		{name: "local turn, hooks trust", command: "echo x > " + filepath.Join(state, "code-hooks-trust.json"), reason: userSettingsReason},
		{name: "local turn, daemon socket", command: "curl --unix-socket " + socket + " http://pw/v1/status", reason: userSettingsReason},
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

// A glob names config the way bash expands it: what it matches on disk, and
// never a dotfile through a wildcard that doesn't start with a dot.
func TestGlobsNameConfigAsBashExpandsThem(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, ".mcp.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(ws, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]bool{
		"echo x > .mcp.js?n":                       true,
		"echo x > .agen?s/settings.json":           true,
		"echo x > .m*":                             true,
		"rm .*.json":                               true,
		"echo x > .mcp.js[!x]n":                    true,
		"echo x > .agen[[:lower:]]s/settings.json": true,
		"echo x > *.json":                          false,
		// Unlike bash, the parser's globbing lets ? and a bracket match a
		// leading dot; that only asks for a confirmation bash wouldn't need.
		"echo x > ?mcp.json":   true,
		"echo x > [.]mcp.json": true,
		"echo x > notes.txt":   false,
		"echo x > {a,b}.json":  false,
		// dotglob, which GLOBIGNORE also turns on, lets a wildcard match a leading dot.
		"shopt -s dotglob; echo x | tee *.json": true,
		"GLOBIGNORE=x; echo x | tee *.json":     true,
	} {
		if got := namesProtectedConfig(command, ws, ws, nil) != ""; got != want {
			t.Errorf("namesProtectedConfig(%q) names config = %v, want %v", command, got, want)
		}
	}
}

// A command naming more paths than the guard reads asks for confirmation with
// that reason, not as a config edit, and stays cheap however many groups multiply.
func TestBraceExpansionIsBounded(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	start := time.Now()
	if got := namesProtectedConfig("echo "+strings.Repeat("{a,b}", 40), ws, ws, nil); got != uncheckedPathsReason {
		t.Fatalf("an expansion past the cap: %q, want %q", got, uncheckedPathsReason)
	}
	if got := namesProtectedConfig("echo "+strings.Repeat("{", 200000), ws, ws, nil); got != uncheckedPathsReason {
		t.Fatalf("a word with too many braces to split: %q, want %q", got, uncheckedPathsReason)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %s", took)
	}
	// Copying the word once per group for each expansion would allocate gigabytes at the most groups a word may hold.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := namesProtectedConfig("echo "+strings.Repeat("{a,b}", shellscan.MaxWordBraces), ws, ws, nil)
	runtime.ReadMemStats(&after)
	if got != uncheckedPathsReason {
		t.Fatalf("the most groups a word may hold: %q, want %q", got, uncheckedPathsReason)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 512<<20 {
		t.Fatalf("the most groups a word may hold allocated %d MiB", alloc>>20)
	}
	if got := namesProtectedConfig("for i in {1..100}; do echo $i; done", ws, ws, nil); got != "" {
		t.Fatalf("a sequence within the cap: %q", got)
	}
}

// A heredoc's body is text the command writes, not a path it names, and a
// substitution's own words are still read.
func TestConfigGuardReadsCommandStructure(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	for command, want := range map[string]bool{
		"cat > notes.txt <<EOF\nsee .mcp.json\nEOF":    false,
		"echo x > \"$(echo .mcp.json)\"":               true,
		"X=.mcp.json":                                  true,
		"echo x > ${UNSET_DIR:-.agents}/settings.json": true,
		"echo x > .mcp.json\necho \"":                  true,
		"echo $(( 1 + 2 )) > out.txt":                  false,
		"cat <<EOF\n$(echo x > .mcp.json)\nEOF":        true,
		"cat <<'EOF'\n$(echo x > .mcp.json)\nEOF":      false,
		`bash -o pipefail -c 'echo x > .m""cp.json'`:   true,
		"eval 'echo x > .mcp.json'":                    true,
		"git commit -m 'document .mcp.json'":           false,
		"p=.mcp; echo x > $p.json":                     true,
		"echo x > ${p:=.mcp}.json":                     true,
		"echo x > ~+/.mcp.json":                        true,
		"curl -sSo.mcp.json https://example.com":       true,
		"((true); true); echo x > .m''cp.json":         true,
		"echo x > .mcp${x@Q}.json":                     true,
		"x='\\056mcp.json'; echo x > ${x@P}":           true,
		"x='\\56mcp.json'; echo x > ${x@E}":            true,
		// A shell's command string follows all of its options, whatever spells the shell's name.
		"bash -c -x 'echo x > .mcp.json'":    true,
		"bash -c -- 'echo x > .mcp.json'":    true,
		`"bash" -c 'echo x > .mcp.json'`:     true,
		"s=bash; $s -c 'echo x > .mcp.json'": true,
		"bash script.sh -c":                  false,
		// An interpreter's code is read as text, as the guard read every command before it parsed them.
		`python3 -c "open('.mcp.json','w').write('{}')"`: true,
		`perl -e 'open(F, ">.mcp.json")'`:                true,
		// Relative paths are read under each directory the command moves to.
		"cd sub && echo x > ../.mcp.json":      true,
		"cd sub; echo x > ../.mcp.js?n":        true,
		"cd sub; echo x > $PWD/../.mcp.json":   true,
		"pushd sub; cd ..; echo x > .mcp.json": true,
		"cd sub && make":                       false,
		"cd - && echo x > notes.txt":           true,
		// A subshell leaves the directory where it was, and what runs in it is read where it moved.
		"(cd sub); echo x > $PWD/.mcp.json":               true,
		"(cd sub); echo x > $PWD/notes.txt":               false,
		"(cd sub; sh -c 'echo x > $PWD/../.mcp.json')":    true,
		"(cd sub; sh -c 'echo x > $PWD/../notes.txt')":    false,
		"(cd sub && make); echo x > notes.txt":            false,
		"echo x > .mcp.json & wait":                       true,
		"dir=$(cd sub && pwd); echo x > \"$dir/out.txt\"": false,
		// Arrays are tracked; which element a[i]= sets is not.
		"a=(.mcp .json); echo x > ${a[0]}${a[1]}":   true,
		`files=(a.go b.go); gofmt -l "${files[@]}"`: false,
		"a[1]=x": true,
		// A script read in more places than piko reads names no paths its first reading misses.
		"A0=1 sh -c 'ls'; A1=1 sh -c 'ls'; A2=1 sh -c 'ls'; A3=1 sh -c 'ls'; B=1 sh -c 'ls'":                                       false,
		"cd a && sh -c 'make'; cd ../b && sh -c 'make'; cd ../c && sh -c 'make'; cd ../d && sh -c 'make'; cd ../e && sh -c 'make'": false,
	} {
		if got := namesProtectedConfig(command, ws, ws, nil) != ""; got != want {
			t.Errorf("namesProtectedConfig(%q) names config = %v, want %v", command, got, want)
		}
	}
}

// A script run inside a subshell that moved names what it does there, whatever cap leaves that call of it unread.
func TestConfigGuardsReadScriptsWhereASubshellMoved(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	asks := permissions.NewEngine(permissions.ModeAcceptEdits, nil)
	asks.SetRules([]permissions.Rule{askRule("EditFile(.agents/settings.json)")})
	for _, guard := range []struct {
		name, dir, script string
		answers           func(command string) bool
	}{
		{"namesProtectedConfig", "sub", "rm $OLDPWD/.mcp.json", func(c string) bool { return namesProtectedConfig(c, ws, ws, nil) == protectedConfigReason }},
		{"namesRuleFile", "sub", "rm $OLDPWD/.agents/settings.json", func(c string) bool { return namesRuleFile(shellscan.Read(c, ws, nil), ws, ws) }},
		{"changesUserSettings", "~", "rm $PWD/.config/pw/code.json", func(c string) bool {
			return changesUserSettings(permissions.ValidateBashCommandInDir(c, permissions.ModeAcceptEdits, ws, ws), c, ws, ws, nil)
		}},
		{"shellPathAsk", "sub", "cd ../.agents; rm settings.json", func(c string) bool { return shellPathAsk(asks, c, nil, ws, ws) != "" }},
	} {
		call := "bash -c '" + guard.script + "'; "
		split := `env -S "bash -c '` + strings.ReplaceAll(guard.script, "$", `\$`) + `'"; `
		moved := "(cd " + guard.dir + "; " + call + "); "
		// spent has scripts whose readings where they run expand to more than piko reads, all together.
		var places, spent, scripts strings.Builder
		spent.WriteString("x=" + strings.Repeat("a", 4096) + "; s=': " + strings.Repeat(strings.Repeat("$x", 64)+" ", 5) + "'; ")
		for i := range 4 {
			fmt.Fprintf(&places, "A%d=1 %s", i, call)
			fmt.Fprintf(&spent, `B%d=1 sh -c "$s"; `, i)
		}
		for i := range 16 {
			fmt.Fprintf(&scripts, "env -S 'true %d'; ", i)
		}
		for limit, command := range map[string]string{
			"none":                        moved,
			"none, then where it was":     moved + call,
			"places one script is read":   places.String() + moved,
			"what the readings expand to": spent.String() + moved + call,
			"scripts":                     call + scripts.String() + "(cd " + guard.dir + "; " + split + ")",
		} {
			if !guard.answers(command) {
				t.Errorf("%s misses %q at the cap on %s", guard.name, guard.script, limit)
			}
		}
	}
}

// An address names the absolute path after its colon, or the relative one after a socat file address, without the options after a comma.
// A script that names configuration only with the variables its own call gives it is asked about whatever calls before it have piko read further: what moves a script, config only known as the command runs, git run by watch, and the command env -S splits.
func TestConfigGuardReadsAScriptPastOtherCalls(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	const block = "'mkdir -p {1..60}/{1..40}'"
	x := "x=" + strings.Repeat("a", 4096) + "; "
	var unset, spending, slots strings.Builder
	for i := range 4 {
		fmt.Fprintf(&unset, "GIT_CONFIG_VALUE_%d=''; ", i)
		fmt.Fprintf(&spending, "GIT_CONFIG_VALUE_%d=$U sh -c %s; ", i, block)
		fmt.Fprintf(&slots, "GIT_CONFIG_VALUE_%d=$U sh -c SCRIPT; ", i)
	}
	const last = "; env D=DIR sh -c SCRIPT"
	for name, command := range map[string]string{
		"moved scripts that spend the budget": "env -C a sh -c " + block + "; env -C a bash -c " + block + last,
		"the script moved in four shells":     "env -C a sh -c SCRIPT; env -C a bash -c SCRIPT; env -C a zsh -c SCRIPT; env -C a dash -c SCRIPT" + last,
		"the same in a script":                `X=SCRIPT; A=1 sh -c 'env -C a sh -c "$X"; env -C a bash -c "$X"; env -C a zsh -c "$X"; env -C a dash -c "$X"; env D=DIR sh -c "$X"'`,
		"computed config, spending":           unset.String() + spending.String() + "true" + last,
		"computed config in four contexts":    unset.String() + slots.String() + "true" + last,
		"config prefixes in a context":        x + "A=1 sh -c '" + strings.Repeat("GIT_CONFIG_VALUE_0=$x git status; ", 600) + "'" + last,
		"git under watch in a context":        x + "A=1 sh -c '" + strings.Repeat("GIT_DIR=$x watch git status; ", 600) + "'" + last,
		"prefixes of env -S":                  x + strings.Repeat("A=$x env -S true; ", 300) + "D=DIR sh -c SCRIPT; D=.",
		"directories env -S moves to":         "env D=DIR sh -c SCRIPT; env -S 'sh -c \"cd /d0; cd /d1; cd /d2; cd /d3; cd /d4; cd /d5; cd /d6\"'",
	} {
		workspace := strings.NewReplacer("D=DIR", "D=sub", "SCRIPT", `'cd "$D/../.agents"; rm settings.json'`).Replace(command)
		if got := namesProtectedConfig(workspace, ws, ws, nil); got != protectedConfigReason {
			t.Errorf("%s: namesProtectedConfig = %q, want %q", name, got, protectedConfigReason)
		}
		if !namesRuleFile(shellscan.Read(workspace, ws, nil), ws, ws) {
			t.Errorf("%s: names no rule file", name)
		}
		user := strings.NewReplacer("D=DIR", "D="+home, "SCRIPT", `'cd "$D/.config/pw"; rm code.json'`).Replace(command)
		if !changesUserSettings(permissions.ValidateBashCommandInDir(user, permissions.ModeAcceptEdits, ws, ws), user, ws, ws, nil) {
			t.Errorf("%s: doesn't change the user's settings", name)
		}
	}
	// A variable a prefix counts up reaches the same count wherever else piko reads that prefix.
	for _, command := range []string{"GIT_CONFIG_VALUE_0=$((n+=1)) git status", "GIT_DIR=$((n+=1)) watch git status"} {
		plain := strings.NewReplacer("GIT_CONFIG", "OTHER", "watch", "other").Replace(command)
		named := shellscan.Read("n=0; "+plain+"; echo $n", ws, nil).Named
		n, err := strconv.Atoi(named[slices.Index(named, "echo")+1])
		if err != nil {
			t.Fatalf("the words of %q: %q", plain, named)
		}
		elements := slices.Repeat([]string{"x"}, n+3)
		elements[n] = "agents/settings.json"
		if got := namesProtectedConfig("a=("+strings.Join(elements, " ")+"); n=0; "+command+"; rm .${a[n]}", ws, ws, nil); got != protectedConfigReason {
			t.Errorf("%q before a path it counts to: namesProtectedConfig = %q, want %q", command, got, protectedConfigReason)
		}
	}
}

func TestOptionValuesReadsAddresses(t *testing.T) {
	for field, want := range map[string]string{
		"UNIX-CONNECT:/run/pw.sock":         "/run/pw.sock",
		"UNIX-CONNECT:/run/pw.sock,retry=3": "/run/pw.sock",
		"UNIX-CONNECT://run/pw.sock":        "//run/pw.sock",
		"unix-connect:pw.sock":              "pw.sock",
		"GOPEN:./pw.sock,retry=3":           "./pw.sock",
		"file:///etc/passwd":                "///etc/passwd",
		"FILE://localhost/etc/passwd":       "/etc/passwd",
		"host:relative/path":                "",
		"HEAD:.mcp.json":                    "",
	} {
		extra := optionValues(field)[1:]
		if (want == "" && len(extra) != 0) || (want != "" && !slices.Contains(extra, want)) {
			t.Errorf("optionValues(%q) adds paths %q, want %q", field, extra, want)
		}
	}
}

// The guard expands in the daemon's own memory, so a command that would expand
// past what it tracks is unchecked rather than expanded.
func TestConfigGuardStaysSmall(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	for _, command := range []string{
		"x=a" + strings.Repeat("; x=$x$x", 40) + "; echo $x",
		"x=" + strings.Repeat("a", 200) + "; echo ${x//?/${x//?/${x//?/${x//?/$x}}}}",
		"echo " + strings.Repeat("$HOME", shellscan.MaxWordParams+1),
		"x=" + strings.Repeat("a", 4000) + "; echo " + strings.Repeat("{a,b}", 12) + strings.Repeat("$x", shellscan.MaxWordParams),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		got := namesProtectedConfig(command, ws, ws, nil)
		runtime.ReadMemStats(&after)
		if got != uncheckedPathsReason {
			t.Errorf("namesProtectedConfig(%.60q) = %q, want %q", command, got, uncheckedPathsReason)
		}
		if took, alloc := time.Since(start), after.TotalAlloc-before.TotalAlloc; took > 5*time.Second || alloc > 256<<20 {
			t.Errorf("namesProtectedConfig(%.60q) took %s and %d MiB", command, took, alloc>>20)
		}
	}
}

// Globbing never opens a FIFO: opening one blocks until a writer comes.
func TestConfigGuardSkipsFIFOs(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := exec.CommandContext(t.Context(), "mkfifo", filepath.Join(ws, "sub", "pipe")).Run(); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan string, 1)
	go func() { done <- namesProtectedConfig("cat s?b/pipe", ws, ws, nil) }()
	select {
	case got := <-done:
		if got != "" {
			t.Fatalf("a glob over a FIFO: %q", got)
		}
	case <-time.After(5 * time.Second):
		// Release the blocked open so the goroutine ends with the test.
		if f, err := os.OpenFile(filepath.Join(ws, "sub", "pipe"), os.O_WRONLY, 0); err == nil {
			f.Close()
		}
		t.Fatal("globbing blocked on a FIFO")
	}
}
