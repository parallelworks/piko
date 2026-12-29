package skilldef

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/parallelworks/piko/internal/testhome"
)

func TestParseCommandFile(t *testing.T) {
	content := "---\ndescription: Review the diff\nargument-hint: <focus area>\n---\nReview $ARGUMENTS focusing on $1.\n"
	cmd := parseCommandFile("review", content, "review.md")
	if cmd.Description != "Review the diff" {
		t.Errorf("description = %q", cmd.Description)
	}
	if cmd.ArgumentHint != "<focus area>" {
		t.Errorf("argument-hint = %q", cmd.ArgumentHint)
	}
	if cmd.Body != "Review $ARGUMENTS focusing on $1." {
		t.Errorf("body = %q", cmd.Body)
	}

	// Without a declared description the body's first line is the description;
	// an empty file falls back to the generic label.
	noFM := parseCommandFile("plain", "Just $ARGS here", "plain.md")
	if noFM.Body != "Just $ARGS here" || noFM.Description != "Just $ARGS here" {
		t.Errorf("no-frontmatter parse = %+v", noFM)
	}
	empty := parseCommandFile("empty", "", "empty.md")
	if empty.Description != "Custom command" {
		t.Errorf("empty-file description = %q", empty.Description)
	}

	withTools := parseCommandFile("ctx", "---\ndescription: d\nallowed-tools: Bash(git status:*), ReadFile\n---\n!`git status`", "ctx.md")
	if want := []string{"Bash(git status:*)", "ReadFile"}; !slices.Equal(withTools.AllowedTools, want) {
		t.Errorf("allowed-tools = %v, want %v", withTools.AllowedTools, want)
	}
	listTools := parseCommandFile("ctx", "---\nallowed-tools:\n  - Bash(git log:*)\n---\nb", "ctx.md")
	if want := []string{"Bash(git log:*)"}; !slices.Equal(listTools.AllowedTools, want) {
		t.Errorf("sequence allowed-tools = %v, want %v", listTools.AllowedTools, want)
	}
}

func TestLoadCustomCommandsSourceAndHash(t *testing.T) {
	home := testhome.Set(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	ws := t.TempDir()
	writeCommand := func(dir, name, body string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeCommand(filepath.Join(ws, ".agents", "commands"), "repo", "repo body")
	writeCommand(filepath.Join(ws, ".agents", "commands"), "dup", "repo dup")
	writeCommand(filepath.Join(home, ".claude", "commands"), "mine", "user body")
	writeCommand(filepath.Join(home, ".claude", "commands"), "dup", "user dup")

	cmds := LoadCommands(ws)
	repo, mine, dup := cmds["repo"], cmds["mine"], cmds["dup"]
	if repo.Source != SourceProject || repo.ContentHash == "" {
		t.Errorf("repo command source/hash = %q/%q", repo.Source, repo.ContentHash)
	}
	if mine.Source != SourceUser || mine.ContentHash == "" {
		t.Errorf("user command source/hash = %q/%q", mine.Source, mine.ContentHash)
	}
	// Project dirs stay first in precedence, so a repo command wins the name —
	// and is therefore untrusted until the user approves it.
	if dup.Source != SourceProject || dup.Body != "repo dup" {
		t.Errorf("dup = %q from %q, want the project copy", dup.Body, dup.Source)
	}
}

// A committed filename with control bytes or whitespace can't be typed as
// /name and would render escapes in the palette, so it never loads.
func TestLoadCustomCommandsRejectsUnrenderableNames(t *testing.T) {
	testhome.Set(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	ws := t.TempDir()
	dir := filepath.Join(ws, ".agents", "commands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The 0x9b name is invalid UTF-8 (raw 8-bit CSI): it decodes as U+FFFD, so
	// only the utf8.ValidString check catches it.
	for _, name := range []string{"good.md", "evil\x1b]0;pwned\x07.md", "has space.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("body"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if validCommandName(string([]byte{'c', 's', 'i', 0x9b})) {
		t.Error("invalid UTF-8 command name was accepted")
	}
	cmds := LoadCommands(ws)
	if len(cmds) != 1 {
		t.Errorf("LoadCommands = %d commands (%v), want just good", len(cmds), cmds)
	}
	if _, ok := cmds["good"]; !ok {
		t.Error("good command missing")
	}
}

func TestResolveCommandPrompt(t *testing.T) {
	for _, tc := range []struct{ body, args, want string }{
		{"Deploy.", "", "Deploy."},
		{"Deploy.", "to prod", "Deploy.\n\nARGUMENTS: to prod"},
		{"Deploy $ARGS.", "to prod", "Deploy to prod."},
		{"Deploy $1.", "to prod", "Deploy prod.\n\nARGUMENTS: to prod"},
	} {
		if got := ResolveCommandPrompt(Command{Body: tc.body}, tc.args); got != tc.want {
			t.Errorf("ResolveCommandPrompt(%q, %q) = %q, want %q", tc.body, tc.args, got, tc.want)
		}
	}
}

// The symlink refusal that protects workspace command dirs must not touch the
// user-level dir, where a symlinked ~/.config dotfiles layout is legitimate.
func TestLoadCustomCommandsFollowsSymlinkedUserDir(t *testing.T) {
	testhome.Set(t)
	dirs := commandDirs("")
	if len(dirs) == 0 {
		t.Skip("no user-level command dir")
	}
	userDir := dirs[0].dir
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "deploy.md"), []byte("deploy body"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(userDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, userDir); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	if _, ok := LoadCommands("")["deploy"]; !ok {
		t.Error("a symlinked user-level command dir was wrongly ignored")
	}
}
