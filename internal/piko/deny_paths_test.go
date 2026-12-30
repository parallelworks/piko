package piko

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/permissions"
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
	for _, kind := range []pathguard.Access{pathguard.Read, pathguard.Write} {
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
