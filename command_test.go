package code

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/charmbracelet/x/ansi"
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

	noFM := parseCommandFile("plain", "Just $ARGS here", "plain.md")
	if noFM.Body != "Just $ARGS here" || noFM.Description != "Custom command" {
		t.Errorf("no-frontmatter parse = %+v", noFM)
	}
}

func TestResolveCommandTemplate(t *testing.T) {
	got := ResolveCommandTemplate("Review $ARGUMENTS focusing on $1 and $2.", "bugs perf")
	want := "Review bugs perf focusing on bugs and perf."
	if got != want {
		t.Errorf("ResolveCommandTemplate = %q, want %q", got, want)
	}
	if got := ResolveCommandTemplate("only $1 set", ""); got != "only  set" {
		t.Errorf("missing positional = %q", got)
	}
}

func TestResolveWorkspace(t *testing.T) {
	dir := t.TempDir()

	t.Run("valid dir", func(t *testing.T) {
		got, err := resolveWorkspace(dir)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !filepath.IsAbs(got) {
			t.Errorf("expected absolute path, got %q", got)
		}
	})

	t.Run("empty defaults to cwd", func(t *testing.T) {
		got, err := resolveWorkspace("")
		if err != nil || got == "" {
			t.Fatalf("empty workspace should default to cwd, got %q err=%v", got, err)
		}
	})

	t.Run("missing dir errors", func(t *testing.T) {
		if _, err := resolveWorkspace(filepath.Join(dir, "nope")); err == nil {
			t.Error("expected error for non-existent workspace")
		}
	})

	t.Run("file is not a directory", func(t *testing.T) {
		f := filepath.Join(dir, "file.txt")
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := resolveWorkspace(f); err == nil {
			t.Error("expected error when workspace is a file")
		}
	})
}

func TestIsSessionRef(t *testing.T) {
	// --resume runs this ref through the check before it becomes a path in the
	// session store, so traversal must not survive it.
	cases := map[string]bool{
		"20260601-143156-96c3":            true,
		"20260601-143156-96C3":            true,
		"latest":                          true,
		"me:provider/model":               false,
		"org:glmzai/glm-5.1":              false,
		"20260601-143156":                 false,
		"random":                          false,
		"":                                false,
		"../../../tmp/x":                  false,
		"../20260601-143156-96c3":         false,
		"20260601-143156-96c3/../../evil": false,
		"sub/20260601-143156-96c3":        false,
	}
	for in, want := range cases {
		if got := isSessionRef(in); got != want {
			t.Errorf("isSessionRef(%q) = %v, want %v", in, got, want)
		}
	}
}

// -p diagnostic rendering: color only when stderr is a terminal, and the
// transcript's ●/⎿ glyphs (never a bare "Task" for a subagent).
func TestOneShotToolRendering(t *testing.T) {
	oneShotColor = false
	if got := oneShotToolHeader("Task", `{"description":"count files","subagent_type":"scout"}`); got != "● scout(count files)" {
		t.Errorf("Task header = %q", got)
	}
	if got := oneShotToolHeader("ReadFile", `{"path":"x.go"}`); got != `● ReadFile(path: "x.go")` {
		t.Errorf("ReadFile header = %q", got)
	}
	if got := oneShotToolResult("wrote 3 bytes\nextra\nlines"); got != "  ⎿ wrote 3 bytes  (+2 lines)" {
		t.Errorf("result = %q", got)
	}
	// No-TTY output must carry no escape codes so a redirected log stays clean.
	if h := oneShotToolHeader("Bash", `{"command":"ls"}`); h != ansi.Strip(h) {
		t.Errorf("non-tty header has escape codes: %q", h)
	}

	oneShotColor = true
	if h := oneShotToolHeader("Bash", `{"command":"ls"}`); h == ansi.Strip(h) {
		t.Error("tty header should carry color codes")
	}
	oneShotColor = false
}
