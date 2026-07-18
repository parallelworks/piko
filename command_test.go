package code

import (
	"os"
	"path/filepath"
	"testing"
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

func TestLoadCustomCommandsFromAgentsDirectory(t *testing.T) {
	workspace := t.TempDir()
	commandsDir := filepath.Join(workspace, ".agents", "commands")
	if err := os.MkdirAll(commandsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\ndescription: Review and attest\nargument-hint: [effort]\n---\nReview $ARGUMENTS.\n"
	if err := os.WriteFile(filepath.Join(commandsDir, "reviewed.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	commands := LoadCustomCommands(workspace)
	reviewed, ok := commands["reviewed"]
	if !ok {
		t.Fatal("expected project .agents command to load")
	}
	if reviewed.Description != "Review and attest" || reviewed.ArgumentHint != "[effort]" {
		t.Fatalf("unexpected command metadata: %+v", reviewed)
	}
	if got := ResolveCommandTemplate(reviewed.Body, "xhigh"); got != "Review xhigh." {
		t.Fatalf("resolved command = %q", got)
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
	cases := map[string]bool{
		"20260601-143156-96c3": true,
		"20260601-143156-96C3": true,
		"latest":               true,
		"me:provider/model":    false,
		"org:glmzai/glm-5.1":   false,
		"20260601-143156":      false,
		"random":               false,
		"":                     false,
	}
	for in, want := range cases {
		if got := isSessionRef(in); got != want {
			t.Errorf("isSessionRef(%q) = %v, want %v", in, got, want)
		}
	}
}
