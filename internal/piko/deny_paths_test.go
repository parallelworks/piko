package piko

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/grep"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func denyEngine(rules ...string) *permissions.Engine {
	e := permissions.NewEngine(permissions.ModeBypass, nil)
	var set []permissions.Rule
	for _, r := range rules {
		set = append(set, denyRule(r))
	}
	e.SetRules(set)
	return e
}

func writeFileContents(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func callTool(t *testing.T, a *Agent, name string, args any) string {
	t.Helper()
	raw, _ := json.Marshal(args)
	result, err := a.currentTools().Execute(t.Context(), parallelworks.ToolCall{Function: parallelworks.FunctionCall{Name: name, Arguments: string(raw)}})
	if err != nil {
		return "error: " + err.Error()
	}
	return result.Text
}

func TestPathRuleAnchors(t *testing.T) {
	home := setTestHome(t)
	ws := fspath.Canonicalize(t.TempDir())
	real := fspath.Canonicalize(t.TempDir())
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		rule, path string
		want       bool
	}{
		{".env", ws + "/.env", true},
		{".env", ws + "/a/b/.env", true},
		{".env", ws + "/.envrc", false},
		{".env", home + "/.env", false},
		{".ENV", ws + "/.env", true},
		{"*.pem", ws + "/certs/key.pem", true},
		{"./.env", ws + "/.env", true},
		{"./.env", ws + "/a/.env", false},
		{"secrets", ws + "/a/secrets/key", true},
		{"secrets/**", ws + "/a/secrets/key", true},
		{"secrets/", ws + "/secrets/key", true},
		{"config/prod.json", ws + "/config/prod.json", true},
		{"config/prod.json", ws + "/a/config/prod.json", false},
		{"**/prod.json", ws + "/a/config/prod.json", true},
		{"../shared", filepath.Dir(ws) + "/shared/x", true},
		{"/etc/**", "/etc/hosts", true},
		{"//etc/hosts", "/etc/hosts", true},
		{"/etc", "/etc/ssh/sshd_config", true},
		{"/etc", "/etcetera", false},
		{"~/.ssh", home + "/.ssh/id_rsa", true},
		{"~/.ssh", ws + "/.ssh/id_rsa", false},
		{"/" + link + "/x", real + "/x", true},
		{"/" + real + "/x", link + "/x", false},
	}
	for _, c := range cases {
		_, _, got := newPathDenials(denyEngine("ReadFile("+c.rule+")"), ws).match(accessRead, c.path, c.path)
		if got != c.want {
			t.Errorf("ReadFile(%s) against %s = %v, want %v", c.rule, c.path, got, c.want)
		}
	}
}

// A workspace or home named like a glob anchors its rules to itself, not to the folders its name would match.
func TestPathRulesHoldInAFolderNamedLikeAGlob(t *testing.T) {
	parent := t.TempDir()
	ws, sibling, home := filepath.Join(parent, "a[1]{b,c}*?"), filepath.Join(parent, "a1bx"), filepath.Join(parent, "h[1]")
	t.Setenv("HOME", home)
	for _, dir := range []string{ws, sibling, home} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		rule, path string
		want       bool
	}{
		{".env", ws + "/.env", true},
		{".env", fspath.Canonicalize(ws) + "/.env", true},
		{"docs/**", ws + "/docs/a.md", true},
		{"~/.ssh", home + "/.ssh/id_rsa", true},
		{".env", sibling + "/.env", false},
		{"docs/**", sibling + "/docs/a.md", false},
	}
	for _, c := range cases {
		_, _, got := newPathDenials(denyEngine("ReadFile("+c.rule+")"), ws).match(accessRead, c.path, c.path)
		if got != c.want {
			t.Errorf("ReadFile(%s) against %s = %v, want %v", c.rule, c.path, got, c.want)
		}
	}
}

// A read rule covers writes too; a rule on a writing tool leaves reads alone.
func TestPathRuleFamilies(t *testing.T) {
	ws := t.TempDir()
	p := filepath.Join(ws, "notes.md")
	for _, c := range []struct {
		rule        string
		read, write bool
	}{
		{"ReadFile(notes.md)", true, true},
		{"GrepSearch(notes.md)", true, true},
		{"EditFile(notes.md)", false, true},
		{"NotebookEdit(notes.md)", false, true},
	} {
		ds := newPathDenials(denyEngine(c.rule), ws)
		if _, _, got := ds.match(accessRead, p, p); got != c.read {
			t.Errorf("%s denies a read = %v, want %v", c.rule, got, c.read)
		}
		if _, _, got := ds.match(accessWrite, p, p); got != c.write {
			t.Errorf("%s denies a write = %v, want %v", c.rule, got, c.write)
		}
	}
}

func TestFileToolsRefuseADeniedPathInEverySpelling(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".env": "SECRET=1", "sub/ok.txt": "fine", "docs/a.md": "doc"})
	if err := os.Symlink(filepath.Join(ws, ".env"), filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{denyRule("ReadFile(.env)"), denyRule("EditFile(docs/**)")}})
	env, link := filepath.Join(ws, ".env"), filepath.Join(ws, "link")
	const linked = " has been denied (a deny rule covers where it leads through a symbolic link)."
	for _, c := range []struct {
		tool string
		args map[string]string
		want string
	}{
		{"ReadFile", map[string]string{"path": ".env"}, "Error: Permission to read " + env + " has been denied."},
		{"ReadFile", map[string]string{"path": "./sub/../.env"}, "Error: Permission to read " + env + " has been denied."},
		{"ReadFile", map[string]string{"path": env}, "Error: Permission to read " + env + " has been denied."},
		{"ReadFile", map[string]string{"path": "link"}, "Error: Permission to read " + link + linked},
		{"WriteFile", map[string]string{"path": "link", "content": "x"}, "Error: Permission to edit " + link + linked},
		{"EditFile", map[string]string{"path": "link", "old_string": "1", "new_string": "2"}, "Error: Permission to edit " + link + linked},
		{"GrepSearch", map[string]string{"pattern": "SECRET", "path": "link"}, "Error: Permission to read " + link + linked},
		{"GlobSearch", map[string]string{"pattern": "*", "path": "link"}, "Error: Permission to read " + link + linked},
		{"WriteFile", map[string]string{"path": ".env", "content": "x"}, "Error: Permission to edit " + env + " has been denied."},
		{"EditFile", map[string]string{"path": ".env", "old_string": "1", "new_string": "2"}, "Error: Permission to edit " + env + " has been denied."},
		{"WriteFile", map[string]string{"path": "docs/b.md", "content": "x"}, "Error: Permission to edit " + filepath.Join(ws, "docs", "b.md") + " has been denied."},
		{"GrepSearch", map[string]string{"pattern": "SECRET", "path": ".env"}, "Error: Permission to read " + env + " has been denied."},
		{"GlobSearch", map[string]string{"pattern": "*", "path": ".env"}, "Error: Permission to read " + env + " has been denied."},
		{"ReadFile", map[string]string{"path": ".ENV"}, "Error: Permission to read " + filepath.Join(ws, ".ENV") + " has been denied."},
		{"WriteFile", map[string]string{"path": "doc\u017f/b.md", "content": "x"}, "Error: Permission to edit " + filepath.Join(ws, "doc\u017f", "b.md") + " has been denied."},
		{"ReadFile", map[string]string{"path": "/System/Volumes/Data" + fspath.Canonicalize(env)}, "Error: Permission to read /System/Volumes/Data" + fspath.Canonicalize(env) + " has been denied."},
	} {
		if got := callTool(t, a, c.tool, c.args); got != c.want {
			t.Errorf("%s %v = %q, want %q", c.tool, c.args, got, c.want)
		}
	}
	if got := callTool(t, a, "ReadFile", map[string]string{"path": "docs/a.md"}); !strings.Contains(got, "doc") {
		t.Errorf("a rule on a writing tool refused a read: %q", got)
	}
	if data, _ := os.ReadFile(env); string(data) != "SECRET=1" {
		t.Errorf(".env was changed: %q", data)
	}
}

func TestNotebookToolsRefuseADeniedPath(t *testing.T) {
	ws := t.TempDir()
	access := &workspaceAccess{engine: denyEngine("ReadFile(*.ipynb)")}
	for _, kind := range []accessKind{accessRead, accessWrite} {
		_, deny, err := openNotebookFile(t.Context(), "NotebookRead", nil, "nb/a.ipynb", ws, access, nil, nil, kind)
		if err != nil || !strings.HasPrefix(deny, "Error: Permission to") {
			t.Errorf("kind %v: deny = %q, err = %v", kind, deny, err)
		}
	}
}

// A link's name doesn't get a notebook tool past the deny rule on the notebook it leads to.
func TestNotebookToolsRefuseALinkToADeniedNotebook(t *testing.T) {
	setTestHome(t)
	dir, pairing := writeTestNotebook(t)
	link := filepath.Join(dir, "link.ipynb")
	if err := os.Symlink(pairing.Path, link); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{Workspace: dir, Mode: permissions.ModeBypass, Rules: []permissions.Rule{denyRule("ReadFile(demo.ipynb)")}, Notebook: pairing})
	for _, c := range []struct {
		tool, verb string
		args       map[string]string
	}{
		{"NotebookRead", "read", map[string]string{"notebook_path": link}},
		{"NotebookEdit", "edit", map[string]string{"notebook_path": link, "cell_id": "load", "new_source": "1 + 1"}},
	} {
		want := "Error: Permission to " + c.verb + " " + link + " has been denied (a deny rule covers where it leads through a symbolic link)."
		if got := callTool(t, a, c.tool, c.args); got != want {
			t.Errorf("%s = %q, want %q", c.tool, got, want)
		}
	}
	if data, _ := os.ReadFile(pairing.Path); string(data) != testNotebook {
		t.Error("the refused edit changed the notebook")
	}
}

func TestSearchesLeaveOutDeniedFiles(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{
		".env":           "needle secret\n",
		"secrets/key":    "needle key\n",
		"app/main.go":    "a\nneedle main\nb\n",
		"app/secrets/x":  "needle nested\n",
		"README.md":      "needle readme\n",
		"app/config.env": "needle config\n",
	})
	if err := os.Symlink(filepath.Join(ws, ".env"), filepath.Join(ws, "app", "env-link")); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{denyRule("ReadFile(.env)"), denyRule("GrepSearch(secrets)")}})
	leaks := func(out string) []string {
		body, noted := strings.CutSuffix(out, "\n(Files these deny rules cover are left out: ReadFile(.env), GrepSearch(secrets))")
		if !noted {
			return []string{"no deny note"}
		}
		var found []string
		for line := range strings.Lines(body) {
			if strings.HasPrefix(line, ".env") || strings.Contains(line, "secret") || strings.Contains(line, "nested") || strings.Contains(line, "env-link") {
				found = append(found, line)
			}
		}
		return found
	}

	glob := callTool(t, a, "GlobSearch", map[string]string{"pattern": "**/*"})
	if found := leaks(glob); len(found) > 0 || !strings.Contains(glob, "app/main.go") || !strings.Contains(glob, "app/config.env") {
		t.Errorf("GlobSearch = %q, leaks %v", glob, found)
	}

	modes := map[string]string{"files_with_matches": "app/main.go", "content": "needle main", "count": "app/main.go:1"}
	for _, rg := range []bool{true, false} {
		if !rg {
			t.Setenv("PATH", t.TempDir())
		} else if _, err := exec.LookPath("rg"); err != nil {
			continue
		}
		for mode, want := range modes {
			out := callTool(t, a, "GrepSearch", map[string]any{"pattern": "needle", "output_mode": mode, "B": 1})
			if found := leaks(out); len(found) > 0 || !strings.Contains(out, want) || !strings.Contains(out, "README.md") {
				t.Errorf("rg %v, %s: GrepSearch = %q, leaks %v", rg, mode, out, found)
			}
		}
	}
}

// A search of one file the rules don't cover reads as it does with no rules: no path on its lines.
func TestGrepOfOneFileKeepsItsOutputWithDenyRules(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep is not installed")
	}
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{"app/main.go": "a\nneedle main\n", ".env": "needle\n"})
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{denyRule("ReadFile(.env)")}})
	if out := callTool(t, a, "GrepSearch", map[string]any{"pattern": "needle", "output_mode": "content", "path": "app/main.go"}); out != "2:needle main" {
		t.Errorf("GrepSearch of one file = %q, want %q", out, "2:needle main")
	}
}

// A search's note names the read rules that can cover files under its root, and nothing for a single file or a root no rule reaches.
func TestSearchNoteNamesTheRulesThatCanApply(t *testing.T) {
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{"app/main.go": "", "docs/a.md": ""})
	ds := newPathDenials(denyEngine("ReadFile(.env)", "ReadFile(./docs/**)", "GrepSearch(.env)", "EditFile(app/**)"), ws)
	for root, want := range map[string]string{
		ws:                                  "(Files these deny rules cover are left out: ReadFile(.env), ReadFile(./docs/**), GrepSearch(.env))",
		filepath.Join(ws, "app"):            "(Files these deny rules cover are left out: ReadFile(.env), GrepSearch(.env))",
		filepath.Join(ws, "app", "main.go"): "",
		t.TempDir():                         "",
	} {
		if got := ds.searchNote(root); got != want {
			t.Errorf("searchNote(%s) = %q, want %q", root, got, want)
		}
	}
}

// The rows of a file a deny rule covers go, with any "--" that would then stand at an end or doubled.
func TestSearchRowsDropDeniedFiles(t *testing.T) {
	ws := t.TempDir()
	ds := newPathDenials(denyEngine("ReadFile(.env)"), ws)
	env, app := filepath.Join(ws, ".env"), filepath.Join(ws, "app.go")
	row := func(path string, n int) grep.Row { return grep.Row{Path: path, Number: n, Sep: ':', Text: "hit"} }
	var sep grep.Row
	for _, c := range []struct{ rows, want []grep.Row }{
		{[]grep.Row{row(app, 1), row(app, 2), sep, row(env, 1), sep, row(app, 9)}, []grep.Row{row(app, 1), row(app, 2), sep, row(app, 9)}},
		{[]grep.Row{row(env, 1), sep, row(app, 2), sep, row(env, 5)}, []grep.Row{row(app, 2)}},
		{[]grep.Row{row(env, 1)}, nil},
	} {
		if got := ds.searchRows(c.rows); !slices.Equal(got, c.want) {
			t.Errorf("searchRows(%v) = %v, want %v", c.rows, got, c.want)
		}
	}
}

func TestBashRefusesADeniedPath(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".env": "SECRET=1", "sub/ok.txt": "fine", "notes.txt": "notes", "a.txt": "a"})
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Rules: []permissions.Rule{denyRule("ReadFile(.env)"), denyRule("EditFile(notes.txt)")}})
	env := filepath.Join(ws, ".env")
	for _, command := range []string{"cat .env", "cat < .env", "echo x | tee .env", "cd sub && cat ../.env", "cat .e*", "grep -r SECRET --include=.env .", "env -S'cat .env'", "trap 'cat .env' EXIT"} {
		got := callTool(t, a, "Bash", map[string]string{"command": command})
		if !strings.HasPrefix(got, "Error: Permission to read ") || !strings.Contains(got, env) {
			t.Errorf("%q = %q", command, got)
		}
	}
	for _, overrides := range []map[string]string{{"F": ".env"}, {"F": "x", "BASH_ENV": "$PWD/.env"}} {
		got := callTool(t, a, "Bash", map[string]any{"command": `cat "$F"`, "env": overrides})
		if !strings.HasPrefix(got, "Error: Permission to read ") || !strings.Contains(got, env) {
			t.Errorf("cat with env %v = %q", overrides, got)
		}
	}
	if got := callTool(t, a, "Bash", map[string]string{"command": "cp a.txt notes.txt"}); got != "Error: Permission to edit "+filepath.Join(ws, "notes.txt")+" has been denied." {
		t.Errorf("a write to a path a writing tool's rule covers = %q", got)
	}
	if got := callTool(t, a, "Bash", map[string]string{"command": "cat notes.txt"}); !strings.Contains(got, "notes") || strings.Contains(got, "denied") {
		t.Errorf("an inspection of a path only a writing tool's rule covers = %q", got)
	}
	if data, _ := os.ReadFile(env); string(data) != "SECRET=1" {
		t.Errorf(".env was changed: %q", data)
	}
}

func TestBashPathRulesFollowWhereBashLooks(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".env": "SECRET=1", "x/q/secret": "fine", "x/y/z/secret": "SECRET=2"})
	writeFileContents(t, home, map[string]string{".ssh/id_rsa": "KEY"})
	engine := denyEngine("ReadFile(.env)", "ReadFile(x/y/z/secret)", "ReadFile(~/.ssh/**)")
	for _, command := range []string{
		"shopt -s nocaseglob; cat .E*",
		"shopt -s globstar; cat x/**/secret",
		"zsh -c 'cat x/**/secret'",
		"ZSH -c 'cat x/**/secret'",
		"CDPATH=$HOME; cd .ssh && cat id_rsa",
		"shopt -s expand_aliases\nalias c='cat .env'\nc",
		"mapfile -C 'cat .env #' -c 1 < x",
	} {
		if refusal, _ := shellDenials(engine, command, nil, ws, ws, permissions.ModeBypass); !strings.HasPrefix(refusal, "Permission to read ") {
			t.Errorf("%q = %q, want a refusal", command, refusal)
		}
	}
}

// Only the configuration guard sets a command's program aside: a deny rule still covers running the file.
func TestDenyRulesCoverTheProgramACommandRuns(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{"bin/secret": "#!/bin/sh\n"})
	engine := denyEngine("ReadFile(bin/secret)")
	if refusal, _ := shellDenials(engine, "./bin/secret --flag", nil, ws, ws, permissions.ModeBypass); !strings.HasPrefix(refusal, "Permission to read ") {
		t.Fatalf("running a denied file = %q, want a refusal", refusal)
	}
}

func TestBashAsksAboutPathsKnownOnlyAsItRuns(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{".env": "SECRET=1", "sub/ok.txt": "fine"})
	for i := range shellscan.MaxGlobEntries {
		writeFileContents(t, ws, map[string]string{fmt.Sprintf("many/%d", i): ""})
	}
	engine := denyEngine("ReadFile(.env)")
	for command, want := range map[string]string{
		"ls many/* >/dev/null; cat .e*":               uncheckedDenyPathsReason,
		"printf -v f %s%s .e nv; cat $f":              uncheckedDenyPathsReason,
		"for f in .e; do cat ${f}nv; done":            uncheckedDenyPathsReason,
		"shopt -s extglob\ncat .@(env)":               uncheckedDenyPathsReason,
		`read -r f < names.txt; cat "$f"`:             uncheckedDenyPathsReason,
		`set -- .e nv; IFS=; cat "$*"`:                uncheckedDenyPathsReason,
		"echo 'cat .env' | bash":                      uncheckedDenyPathsReason,
		"PS4='$(cat .env >&2)'; set -x; :":            uncheckedDenyPathsReason,
		"let 'a[$(cat .env >&2)]=1'":                  uncheckedDenyPathsReason,
		"awk '{print $(NF-1)}' sub/ok.txt":            "",
		`for f in sub/*; do cat "$f"; done`:           "",
		`f() { cat "$1"; }; f sub/ok.txt`:             "",
		"for ((i = 0; i < 2; i++)); do echo $i; done": "",
	} {
		if refusal, unchecked := shellDenials(engine, command, nil, ws, ws, permissions.ModeBypass); refusal != "" || unchecked != want {
			t.Errorf("%q = %q, %q; want an ask of %q", command, refusal, unchecked, want)
		}
	}
}

// A deny rule refuses an outside read before the outside-workspace prompt, so nobody approves a read that can't happen.
func TestDeniedOutsideReadNeverPrompts(t *testing.T) {
	setTestHome(t)
	outside := t.TempDir()
	writeFileContents(t, outside, map[string]string{"key": "x"})
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeAcceptEdits, Rules: []permissions.Rule{denyRule("ReadFile(/" + outside + ")")}})
	a.SetInteractiveCallbacks(func(context.Context, string, string, string) approval.Answer {
		t.Error("a denied read prompted")
		return approval.Answer{Allowed: true}
	}, nil, nil)
	for tool, args := range map[string]map[string]string{
		"ReadFile":   {"path": filepath.Join(outside, "key")},
		"GlobSearch": {"pattern": "*", "path": outside},
		"GrepSearch": {"pattern": "x", "path": outside},
	} {
		if got := callTool(t, a, tool, args); !strings.Contains(got, "has been denied") {
			t.Errorf("%s = %q", tool, got)
		}
	}
}
