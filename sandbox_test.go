package code

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestWritableShellRootsExcludeFileToolGrants(t *testing.T) {
	setTestHome(t)
	plans, err := PlanDir()
	if err != nil {
		t.Fatal(err)
	}
	plans = canonicalizeAncestor(plans)
	scratch := canonicalizePath(t.TempDir())
	exact := filepath.Join(scratch, "exact")
	d := newApprovedDirectories(map[string]bool{plans: true, exact: false, scratch: true})
	if got := d.roots(); !slices.Equal(got, []string{scratch}) {
		t.Fatalf("writable shell roots = %q, want only the approved subtree %q", got, scratch)
	}
	if !d.contains(plans) || !d.contains(exact) {
		t.Fatal("filtering shell roots removed a file tool grant")
	}
}

func TestResolveSandboxedPath(t *testing.T) {
	tests := []struct {
		name      string
		workspace string
		requested string
		want      string
		wantErr   bool
	}{
		{"relative path", "/workspace", "src/main.go", "/workspace/src/main.go", false},
		{"absolute within workspace", "/workspace", "/workspace/src/main.go", "/workspace/src/main.go", false},
		{"workspace root", "/workspace", ".", "/workspace", false},
		{"traversal escape", "/workspace", "../../etc/passwd", "", true},
		{"absolute escape", "/workspace", "/etc/passwd", "", true},
		{"nested traversal", "/workspace", "src/../../etc/passwd", "", true},
		{"dot-dot at boundary", "/workspace", "../workspace-other/file", "", true},
		{"workspace itself", "/workspace", "/workspace", "/workspace", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveSandboxedPath(tt.workspace, tt.requested)
			if (err != nil) != tt.wantErr {
				t.Errorf("ResolveSandboxedPath() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !tt.wantErr && got != tt.want {
				t.Errorf("ResolveSandboxedPath() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestResolveSandboxedPathSymlinkEscape verifies that a symlink inside the
// workspace pointing outside it cannot be used to read or write past the
// boundary — the canonicalized target is rejected.
func TestResolveSandboxedPathSymlinkEscape(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("top secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A symlink inside the workspace that points at the outside directory.
	link := filepath.Join(ws, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	// Reading through the symlink must be rejected.
	if _, err := ResolveSandboxedPath(ws, "escape/secret.txt"); err == nil {
		t.Error("expected symlink read escape to be rejected, got nil error")
	}
	// Writing a new file through the symlink must be rejected too.
	if _, err := ResolveSandboxedPath(ws, "escape/planted.txt"); err == nil {
		t.Error("expected symlink write escape to be rejected, got nil error")
	}
	// Writing through a symlinked ancestor with a not-yet-existent intermediate
	// directory must also be rejected: the immediate parent (escape/newsub) does
	// not exist, so a naive "resolve only the parent" check would fall back to the
	// lexical path and let the write escape.
	if _, err := ResolveSandboxedPath(ws, "escape/newsub/planted.txt"); err == nil {
		t.Error("expected symlink write escape through missing intermediate dir to be rejected, got nil error")
	}

	// A genuine in-workspace path still resolves, including one whose parent dirs
	// do not exist yet.
	if _, err := ResolveSandboxedPath(ws, "real.txt"); err != nil {
		t.Errorf("expected in-workspace path to resolve, got %v", err)
	}
	if _, err := ResolveSandboxedPath(ws, "newdir/nested/real.txt"); err != nil {
		t.Errorf("expected in-workspace path with new parent dirs to resolve, got %v", err)
	}
}
