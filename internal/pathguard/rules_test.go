package pathguard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/shellscan"
	"github.com/parallelworks/piko/internal/testhome"
)

func denyEngine(rules ...string) *permissions.Engine {
	e := permissions.NewEngine(permissions.ModeBypass, nil)
	var set []permissions.Rule
	for _, r := range rules {
		set = append(set, permissions.Rule{Raw: r, Source: permissions.SourceUser, Kind: permissions.KindDeny})
	}
	e.SetRules(set)
	return e
}

func writeFileContents(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		testhome.WriteFile(t, filepath.Join(root, rel), content)
	}
}

func TestPathRuleAnchors(t *testing.T) {
	home := testhome.Set(t)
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
		_, _, got := Denials(denyEngine("ReadFile("+c.rule+")"), ws).Match(Read, c.path, c.path)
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
		_, _, got := Denials(denyEngine("ReadFile("+c.rule+")"), ws).Match(Read, c.path, c.path)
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
		ds := Denials(denyEngine(c.rule), ws)
		if _, _, got := ds.Match(Read, p, p); got != c.read {
			t.Errorf("%s denies a read = %v, want %v", c.rule, got, c.read)
		}
		if _, _, got := ds.Match(Write, p, p); got != c.write {
			t.Errorf("%s denies a write = %v, want %v", c.rule, got, c.write)
		}
	}
}

// A search's note names the read rules that can cover files under its root, and nothing for a single file or a root no rule reaches.
func TestSearchNoteNamesTheRulesThatCanApply(t *testing.T) {
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{"app/main.go": "", "docs/a.md": ""})
	ds := Denials(denyEngine("ReadFile(.env)", "ReadFile(./docs/**)", "GrepSearch(.env)", "EditFile(app/**)"), ws)
	for root, want := range map[string]string{
		ws:                                  "(Files these deny rules cover are left out: ReadFile(.env), ReadFile(./docs/**), GrepSearch(.env))",
		filepath.Join(ws, "app"):            "(Files these deny rules cover are left out: ReadFile(.env), GrepSearch(.env))",
		filepath.Join(ws, "app", "main.go"): "",
		t.TempDir():                         "",
	} {
		if got := ds.SearchNote(root); got != want {
			t.Errorf("SearchNote(%s) = %q, want %q", root, got, want)
		}
	}
}

func TestBashPathRulesFollowWhereBashLooks(t *testing.T) {
	home := testhome.Set(t)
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
		if refusal, _ := ShellDenials(engine, command, nil, ws, ws, permissions.ModeBypass); !strings.HasPrefix(refusal, "Permission to read ") {
			t.Errorf("%q = %q, want a refusal", command, refusal)
		}
	}
}

// Only the configuration guard sets a command's program aside: a deny rule still covers running the file.
func TestDenyRulesCoverTheProgramACommandRuns(t *testing.T) {
	testhome.Set(t)
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{"bin/secret": "#!/bin/sh\n"})
	engine := denyEngine("ReadFile(bin/secret)")
	if refusal, _ := ShellDenials(engine, "./bin/secret --flag", nil, ws, ws, permissions.ModeBypass); !strings.HasPrefix(refusal, "Permission to read ") {
		t.Fatalf("running a denied file = %q, want a refusal", refusal)
	}
}

func TestBashAsksAboutPathsKnownOnlyAsItRuns(t *testing.T) {
	testhome.Set(t)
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
		if refusal, unchecked := ShellDenials(engine, command, nil, ws, ws, permissions.ModeBypass); refusal != "" || unchecked != want {
			t.Errorf("%q = %q, %q; want an ask of %q", command, refusal, unchecked, want)
		}
	}
}

// A move or delete of a folder holding a rule file takes the file with it; the workspace itself is left out.
func TestBypassAsksBeforeMovingAFolderDenyRulesLoadFrom(t *testing.T) {
	testhome.Set(t)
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
		if _, unchecked := ShellDenials(engine, command, nil, ws, ws, permissions.ModeBypass); strings.Contains(unchecked, RuleFileReason) != asks {
			t.Errorf("%q: unchecked = %q, want an ask: %v", command, unchecked, asks)
		}
	}
}
