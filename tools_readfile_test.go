package code

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

// TestReadFileReturnsImage verifies ReadFile returns an image file as viewable
// image content instead of the binary-file refusal, while a non-image binary
// still refuses.
func TestReadFileReturnsImage(t *testing.T) {
	ws := t.TempDir()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "diagram.png"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := &ReadFileTool{workspace: ws}
	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"diagram.png"}`))
	if err != nil {
		t.Fatalf("ExecuteResult error: %v", err)
	}
	if len(res.Images) != 1 {
		t.Fatalf("want 1 image, got %d (text=%q)", len(res.Images), res.Text)
	}
	if !strings.HasPrefix(res.Images[0].Mime, "image/") || len(res.Images[0].Data) == 0 {
		t.Errorf("bad image attachment: mime=%q bytes=%d", res.Images[0].Mime, len(res.Images[0].Data))
	}
	if res.Text == "" {
		t.Error("image result should carry a text placeholder")
	}

	if err := os.WriteFile(filepath.Join(ws, "blob.bin"), []byte{0, 1, 2, 0, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ = tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"blob.bin"}`))
	if len(res.Images) != 0 || !strings.Contains(res.Text, "binary file") {
		t.Errorf("non-image binary should refuse: images=%d text=%q", len(res.Images), res.Text)
	}
}

// TestReadFileOutsideWorkspace covers the outside-workspace read authorization
// paths: fail-closed with no prompt, --add-dir grant, bypass mode, allowlist
// grant, confirm approval (with session dir approval), and denial.
func TestReadFileOutsideWorkspace(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "notes.txt")
	if err := os.WriteFile(target, []byte("secret notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(outside, "more.txt")
	if err := os.WriteFile(sibling, []byte("more\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rawArgs := func(path string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"path":%q}`, path))
	}

	t.Run("fail closed without confirm", func(t *testing.T) {
		tool := &ReadFileTool{workspace: ws, engine: permissions.NewEngine(permissions.ModeAcceptEdits, nil)}
		res, err := tool.ExecuteResult(t.Context(), rawArgs(target))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Text, "outside the workspace") || !strings.Contains(res.Text, "--add-dir") {
			t.Errorf("expected fail-closed guidance, got %q", res.Text)
		}
	})

	t.Run("add-dir grant reads silently", func(t *testing.T) {
		tool := &ReadFileTool{
			workspace:    ws,
			engine:       permissions.NewEngine(permissions.ModeAcceptEdits, nil),
			approvedDirs: approvedDirSet([]string{outside}),
		}
		res, err := tool.ExecuteResult(t.Context(), rawArgs(target))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Text, "secret notes") {
			t.Errorf("expected file contents, got %q", res.Text)
		}
	})

	t.Run("bypass mode reads silently", func(t *testing.T) {
		tool := &ReadFileTool{workspace: ws, engine: permissions.NewEngine(permissions.ModeBypass, nil)}
		res, err := tool.ExecuteResult(t.Context(), rawArgs(target))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Text, "secret notes") {
			t.Errorf("expected file contents, got %q", res.Text)
		}
	})

	t.Run("bare ReadFile allowlist entry does not widen the read scope", func(t *testing.T) {
		tool := &ReadFileTool{
			workspace: ws,
			engine:    permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{"ReadFile"})),
		}
		res, err := tool.ExecuteResult(t.Context(), rawArgs(target))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Text, "outside the workspace") {
			t.Errorf("a whole-tool entry must not grant filesystem-wide reads, got %q", res.Text)
		}
	})

	t.Run("path-scoped allowlist entry reads silently", func(t *testing.T) {
		scoped := "ReadFile(" + canonicalizePath(outside) + "/**)"
		tool := &ReadFileTool{
			workspace: ws,
			engine:    permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{scoped})),
		}
		res, err := tool.ExecuteResult(t.Context(), rawArgs(target))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Text, "secret notes") {
			t.Errorf("expected file contents, got %q", res.Text)
		}
	})

	t.Run("path-scoped allowlist entry does not match other paths", func(t *testing.T) {
		scoped := "ReadFile(" + canonicalizePath(outside) + "/**)"
		other := t.TempDir()
		otherFile := filepath.Join(other, "x.txt")
		if err := os.WriteFile(otherFile, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		tool := &ReadFileTool{
			workspace: ws,
			engine:    permissions.NewEngine(permissions.ModeAcceptEdits, permissions.NewAllowlist([]string{scoped})),
		}
		res, err := tool.ExecuteResult(t.Context(), rawArgs(otherFile))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Text, "outside the workspace") {
			t.Errorf("a scoped grant must not match paths outside its prefix, got %q", res.Text)
		}
	})

	t.Run("confirm approval allows once and re-prompts for siblings", func(t *testing.T) {
		prompts := 0
		tool := &ReadFileTool{
			workspace: ws,
			engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
			confirm: func(command, reason string) (bool, string) {
				prompts++
				if !strings.Contains(command, target) && !strings.Contains(command, sibling) {
					t.Errorf("unexpected prompt: command=%q reason=%q", command, reason)
				}
				return true, ""
			},
		}
		res, err := tool.ExecuteResult(t.Context(), rawArgs(target))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Text, "secret notes") {
			t.Errorf("expected file contents, got %q", res.Text)
		}
		res, err = tool.ExecuteResult(t.Context(), rawArgs(sibling))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Text, "more") {
			t.Errorf("expected sibling contents, got %q", res.Text)
		}
		if prompts != 2 {
			t.Errorf("allow-once must not approve the directory; want 2 prompts, got %d", prompts)
		}
	})

	t.Run("session dir approval skips further prompts", func(t *testing.T) {
		prompts := 0
		tool := &ReadFileTool{
			workspace: ws,
			engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
			confirm: func(command, reason string) (bool, string) {
				prompts++
				return true, ""
			},
		}
		tool.approveDir(outside)
		if _, err := tool.ExecuteResult(t.Context(), rawArgs(target)); err != nil {
			t.Fatal(err)
		}
		if _, err := tool.ExecuteResult(t.Context(), rawArgs(sibling)); err != nil {
			t.Fatal(err)
		}
		if prompts != 0 {
			t.Errorf("approved dir must not prompt; got %d prompts", prompts)
		}
	})

	t.Run("plan mode ignores the allowlist for outside reads", func(t *testing.T) {
		scoped := "ReadFile(" + canonicalizePath(outside) + "/**)"
		tool := &ReadFileTool{
			workspace: ws,
			engine:    permissions.NewEngine(permissions.ModePlan, permissions.NewAllowlist([]string{scoped})),
		}
		res, err := tool.ExecuteResult(t.Context(), rawArgs(target))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Text, "outside the workspace") {
			t.Errorf("plan mode must not honor allowlist grants for outside reads, got %q", res.Text)
		}
	})

	t.Run("AllowDir approval routes to read approvals, not Bash", func(t *testing.T) {
		// The confirm command carries the canonical resolved path, so mirror that here.
		canonicalTarget := canonicalizePath(target)
		agent := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeAcceptEdits})
		agent.ApprovePathsFromCommand(readFileConfirmPrefix+canonicalTarget, outsideFileConfirmReason)

		var rf *ReadFileTool
		var bash *BashTool
		for _, tl := range agent.tools.tools {
			switch v := tl.(type) {
			case *ReadFileTool:
				rf = v
			case *BashTool:
				bash = v
			}
		}
		if rf == nil || !dirSetContains(rf.approvedDirs, canonicalTarget) {
			t.Error("expected the file's directory to be approved for reads")
		}
		if bash != nil && len(bash.approvedDirs) != 0 {
			t.Errorf("a read approval must not grant Bash write approvals, got %v", bash.approvedDirs)
		}
	})

	t.Run("denial returns feedback", func(t *testing.T) {
		tool := &ReadFileTool{
			workspace: ws,
			engine:    permissions.NewEngine(permissions.ModeAcceptEdits, nil),
			confirm: func(command, reason string) (bool, string) {
				return false, "not that file"
			},
		}
		res, err := tool.ExecuteResult(t.Context(), rawArgs(target))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Text, "user denied read outside the workspace") || !strings.Contains(res.Text, "not that file") {
			t.Errorf("expected denial with feedback, got %q", res.Text)
		}
	})
}

// TestReadFileLongLine verifies a file whose single line exceeds the historical
// 1MB scanner buffer is truncated and returned rather than failing the read.
func TestReadFileLongLine(t *testing.T) {
	ws := t.TempDir()
	long := strings.Repeat("a", 3*1024*1024) // 3MB, no newline
	if err := os.WriteFile(filepath.Join(ws, "min.js"), []byte(long), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := &ReadFileTool{workspace: ws}
	out, err := tool.Execute(t.Context(), json.RawMessage(`{"path":"min.js"}`))
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if strings.Contains(out, "token too long") {
		t.Fatalf("read failed on long line: %q", out)
	}
	if !strings.Contains(out, "(line truncated)") {
		t.Errorf("expected the long line to be truncated, got: %.80q", out)
	}
	if len(out) > maxLineBytes+200 {
		t.Errorf("output not truncated: %d bytes", len(out))
	}
}

// TestReadFileOffsetLimit verifies offset/limit windowing and the trailing
// "more lines" count.
func TestReadFileOffsetLimit(t *testing.T) {
	ws := t.TempDir()
	var b strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "line%d\n", i)
	}
	if err := os.WriteFile(filepath.Join(ws, "f.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := &ReadFileTool{workspace: ws}
	out, err := tool.Execute(t.Context(), json.RawMessage(`{"path":"f.txt","offset":2,"limit":3}`))
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !strings.Contains(out, "line3") || strings.Contains(out, "line2") {
		t.Errorf("offset not applied correctly: %q", out)
	}
	if strings.Contains(out, "line6") {
		t.Errorf("limit not applied correctly: %q", out)
	}
	if !strings.Contains(out, "5 more lines") {
		t.Errorf("expected remaining-line count, got: %q", out)
	}
}
