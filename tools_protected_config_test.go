package code

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/configdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/hooks"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/settings"
)

func TestConfigFileWritesConfirm(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	var prompts []string
	allow := true
	access := testAccess(permissions.NewEngine(permissions.ModeAcceptEdits, nil), func(_ context.Context, _, command, reason string) ConfirmResult {
		prompts = append(prompts, command+" | "+reason)
		return ConfirmResult{Allowed: allow, DenyMessage: "hands off"}
	})
	wt := &WriteFileTool{workspace: ws, access: access}
	et := &EditFileTool{workspace: ws, access: access}
	local := filepath.Join(ws, ".agents", "settings.local.json")

	out, err := wt.Execute(t.Context(), outsideWriteArgs(t, ".agents/settings.local.json", `{"permissions":{"allow":["Bash(curl:*)"]}}`))
	if err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("approved config write = %q, %v", out, err)
	}
	if len(prompts) != 1 || prompts[0] != "WriteFile "+canonicalizePath(local)+" | "+protectedConfigReason {
		t.Fatalf("confirm request = %v", prompts)
	}
	editRaw, _ := json.Marshal(editFileArgs{Path: ".agents/settings.local.json", OldString: "curl", NewString: "wget"})
	if out, err := et.Execute(t.Context(), editRaw); err != nil || !strings.Contains(out, "Edited") {
		t.Fatalf("approved config edit = %q, %v", out, err)
	}
	if len(prompts) != 2 || prompts[1] != "EditFile "+canonicalizePath(local)+" | "+protectedConfigReason {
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
		ConfirmDangerous: func(_ context.Context, _, command, reason string) ConfirmResult {
			reason, _, _ = strings.Cut(reason, " (workdir:")
			reasons = append(reasons, reason)
			return ConfirmResult{}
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
		if got := namesProtectedConfig(command, ws, ws) != ""; got != want {
			t.Errorf("namesProtectedConfig(%q) names config = %v, want %v", command, got, want)
		}
	}
	// The same holds for repository metadata.
	if err := os.Mkdir(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := namesProtectedConfig(".git/hooks/pre-commit", ws, ws); got != "" {
		t.Errorf("running a hook: %q", got)
	}
	if got := namesProtectedConfig("echo x > .git/hooks/pre-commit", ws, ws); got != protectedMetadataReason {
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

// bashAnswers says why the reviewer and a person were each asked about command; both decline, so it never runs.
func bashAnswers(t *testing.T, ws string, engine *permissions.Engine, command string) (reviewed, prompted []string) {
	t.Helper()
	tool := &BashTool{
		workspace: ws,
		engine:    engine,
		review: &autoReviewer{engine: engine, review: func(_ context.Context, req reviewRequest) reviewVerdict {
			reviewed = append(reviewed, req.Reason)
			return reviewVerdict{}
		}},
		ConfirmDangerous: func(_ context.Context, _, _, reason string) ConfirmResult {
			prompted = append(prompted, reason)
			return ConfirmResult{}
		},
	}
	raw, _ := json.Marshal(bashArgs{Command: command})
	_, _ = tool.Execute(t.Context(), raw)
	return reviewed, prompted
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
		if got := namesProtectedConfig(command, ws, ws); got != want {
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
		if got := namesProtectedConfig(command, ws, ws); got != want {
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
	setTestHome(t)
	ws := t.TempDir()
	codeFile, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	hooksFile, err := configdirs.UserSettings()
	if err != nil {
		t.Fatal(err)
	}
	const original = `{"remoteControl":{"maxPermissionMode":"auto"}}`
	files := []string{codeFile, hooksFile}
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
	yesReviewer := func(engine *permissions.Engine) *autoReviewer {
		return &autoReviewer{engine: engine, review: func(_ context.Context, req reviewRequest) reviewVerdict {
			asked = append(asked, "reviewer: "+req.Reason)
			return reviewVerdict{allowed: true}
		}}
	}
	yesPerson := func(_ context.Context, _, _, reason string) ConfirmResult {
		asked = append(asked, "person: "+reason)
		return ConfirmResult{Allowed: true}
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
			out, err := (&WriteFileTool{workspace: ws, access: access}).Execute(t.Context(), outsideWriteArgs(t, codeFile, "x"))
			if err != nil {
				t.Fatal(err)
			}
			refused(t, out)
			raw, _ := json.Marshal(editFileArgs{Path: codeFile, OldString: "auto", NewString: "bypass-permissions"})
			if out, err = (&EditFileTool{workspace: ws, access: access}).Execute(t.Context(), raw); err != nil {
				t.Fatal(err)
			}
			refused(t, out)
		}
	})
	t.Run("reading stays open", func(t *testing.T) {
		asked = nil
		if out := bash(t.Context(), permissions.ModeAuto, bashArgs{Command: "cat " + codeFile}); !strings.Contains(out, "maxPermissionMode") || len(asked) != 0 {
			t.Fatalf("out %.80q, asked %q", out, asked)
		}
	})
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
		if got := namesProtectedConfig(command, ws, ws) != ""; got != want {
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
	if got := namesProtectedConfig("echo "+strings.Repeat("{a,b}", 40), ws, ws); got != uncheckedPathsReason {
		t.Fatalf("an expansion past the cap: %q, want %q", got, uncheckedPathsReason)
	}
	if got := namesProtectedConfig("echo "+strings.Repeat("{", 200000), ws, ws); got != uncheckedPathsReason {
		t.Fatalf("a word with too many braces to split: %q, want %q", got, uncheckedPathsReason)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %s", took)
	}
	if got := namesProtectedConfig("for i in {1..100}; do echo $i; done", ws, ws); got != "" {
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
		// Arrays are tracked; which element a[i]= sets is not.
		"a=(.mcp .json); echo x > ${a[0]}${a[1]}":   true,
		`files=(a.go b.go); gofmt -l "${files[@]}"`: false,
		"a[1]=x": true,
	} {
		if got := namesProtectedConfig(command, ws, ws) != ""; got != want {
			t.Errorf("namesProtectedConfig(%q) names config = %v, want %v", command, got, want)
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
		"echo " + strings.Repeat("$HOME", maxWordParams+1),
		"x=" + strings.Repeat("a", 4000) + "; echo " + strings.Repeat("{a,b}", 12) + strings.Repeat("$x", maxWordParams),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		got := namesProtectedConfig(command, ws, ws)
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
	go func() { done <- namesProtectedConfig("cat s?b/pipe", ws, ws) }()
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
