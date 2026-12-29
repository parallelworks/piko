package piko

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceFilePreview(t *testing.T) {
	s := newRoutesTestServer(t)
	id := NewSessionId()
	workspace := t.TempDir()
	ls, err := s.createSession(id, serverapi.CreateSessionRequest{Workspace: workspace, Model: "o:p/m", RemoteControl: new(true)}, false, false)
	require.NoError(t, err)
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(workspace, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	write("AGENTS.md", "# Documentation\n\nUncommitted text.")
	write("docs/Package map #1.MARKDOWN", "# Go packages")
	write("empty.md", "")
	write("src/main.go", "package main\n\nfunc main() {}\n")
	write("Makefile", "check:\n\tgo test ./...\n")
	write(".github/workflows/lint.yml", "name: lint\n")
	write(".env", "TOKEN=not-for-preview")
	write(".ssh/config", "Host test")
	write("keys/signing.PEM", "not for preview")
	write("keys/id_ed25519", "not for preview")
	write("keys/notes.txt", "-----BEGIN OPENSSH PRIVATE KEY-----\nexample\n-----END OPENSSH PRIVATE KEY-----\n")
	write("keys/export.asc", "-----BEGIN PGP PRIVATE KEY BLOCK-----\nexample\n-----END PGP PRIVATE KEY BLOCK-----\n")
	write("keys/deploy.ppk", "PuTTY-User-Key-File-3: ssh-ed25519")
	write("keys/deploy.txt", "PuTTY-User-Key-File-3: ssh-ed25519\nPrivate-Lines: 1\nAAAA\n")
	write(".docker/config.json", "{}")
	write("large.go", strings.Repeat("x", maxWorkspacePreviewBytes+1))
	write("binary.go", "text\x00")
	write("invalid-utf8.md", "\xff")
	write("private.md", "Private")
	write("approval.md", "Requires approval")
	write(".agents/worktrees/other/README.md", "separate worktree")
	write(".git/notes.md", "git metadata")
	write("nested/.git", "nested checkout")
	write("nested/README.md", "outside the active checkout")
	require.NoError(t, os.Mkdir(filepath.Join(workspace, "directory.md"), 0o755))
	ls.agent.engine.SetRules([]permissions.Rule{denyRule("ReadFile(private.md)"), askRule("ReadFile(approval.md)")})

	handler := s.handler()
	request := func(session, name string, remote bool) *httptest.ResponseRecorder {
		t.Helper()
		target := "/v1/sessions/" + session + "/workspace-file?" + url.Values{"path": {name}}.Encode()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if remote {
			req.Header.Set(serverapi.UserHeader, "alice")
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		return out
	}
	for _, tc := range []struct{ path, want string }{
		{"AGENTS.md", "# Documentation\n\nUncommitted text."},
		{"docs/Package map #1.MARKDOWN", "# Go packages"},
		{"empty.md", ""},
		{"src/main.go", "package main\n\nfunc main() {}\n"},
		{"Makefile", "check:\n\tgo test ./...\n"},
		{".github/workflows/lint.yml", "name: lint\n"},
	} {
		out := request(id, tc.path, true)
		require.Equal(t, http.StatusOK, out.Code, out.Body.String())
		require.Equal(t, "no-store", out.Header().Get("Cache-Control"))
		var body serverapi.WorkspaceFilePreview
		require.NoError(t, json.Unmarshal(out.Body.Bytes(), &body))
		require.Equal(t, tc.want, body.Content)
	}
	for path, status := range map[string]int{
		"": http.StatusUnprocessableEntity, "../outside.md": http.StatusUnprocessableEntity,
		"/absolute.md": http.StatusUnprocessableEntity, "docs/../AGENTS.md": http.StatusUnprocessableEntity,
		`C:\absolute.md`: http.StatusUnprocessableEntity, ".": http.StatusUnprocessableEntity,
		"directory.md": http.StatusNotFound, "missing.go": http.StatusNotFound,
		"large.go": http.StatusRequestEntityTooLarge, "binary.go": http.StatusUnsupportedMediaType,
		".env": http.StatusForbidden, ".ssh/config": http.StatusForbidden,
		"keys/signing.PEM": http.StatusForbidden, "keys/id_ed25519": http.StatusForbidden,
		"keys/notes.txt":  http.StatusForbidden,
		"keys/export.asc": http.StatusForbidden,
		"keys/deploy.ppk": http.StatusForbidden, "keys/deploy.txt": http.StatusForbidden,
		"invalid-utf8.md": http.StatusUnsupportedMediaType, "private.md": http.StatusForbidden,
		"approval.md": http.StatusForbidden, ".git/notes.md": http.StatusForbidden,
		".agents/worktrees/other/README.md": http.StatusForbidden,
		"nested/README.md":                  http.StatusNotFound,
	} {
		out := request(id, path, true)
		require.Equal(t, status, out.Code, "%q: %s", path, out.Body.String())
	}
	t.Run("symbolic links", func(t *testing.T) {
		if err := os.Symlink("AGENTS.md", filepath.Join(workspace, "link.md")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		require.NoError(t, os.Symlink("docs", filepath.Join(workspace, "alias")))
		require.Equal(t, http.StatusNotFound, request(id, "link.md", true).Code)
		require.Equal(t, http.StatusNotFound, request(id, "alias/Package map #1.MARKDOWN", true).Code)
	})
	t.Run("hard link", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "other.md")
		testhome.WriteFile(t, outside, "outside the workspace")
		require.NoError(t, os.Link(outside, filepath.Join(workspace, "hard-link.md")))
		require.Equal(t, http.StatusNotFound, request(id, "hard-link.md", true).Code)
	})
	for root, status := range map[string]int{
		".docker": http.StatusForbidden, ".codex": http.StatusForbidden,
		"gcloud": http.StatusForbidden, filepath.Join(".config", "gh"): http.StatusForbidden,
		"gh": http.StatusOK, filepath.Join("tools", "gcloud-fork"): http.StatusOK,
	} {
		t.Run("workspace under "+root, func(t *testing.T) {
			write(filepath.Join(root, "config.json"), "{}")
			secretID := NewSessionId()
			_, err := s.createSession(secretID, serverapi.CreateSessionRequest{Workspace: filepath.Join(workspace, root), Model: "o:p/m", RemoteControl: new(true)}, false, false)
			require.NoError(t, err)
			require.Equal(t, status, request(secretID, "config.json", true).Code)
		})
	}
	t.Run("separate Git metadata without a working git", func(t *testing.T) {
		brokenID := NewSessionId()
		brokenWorkspace := t.TempDir()
		metadata := filepath.Join(brokenWorkspace, "broken-metadata")
		testhome.Git(t, brokenWorkspace, "init", "--separate-git-dir", metadata)
		testhome.WriteFile(t, filepath.Join(metadata, "notes.txt"), "Git metadata")
		require.NoError(t, os.Remove(filepath.Join(metadata, "HEAD")))
		_, err := s.createSession(brokenID, serverapi.CreateSessionRequest{Workspace: brokenWorkspace, Model: "o:p/m", RemoteControl: new(true)}, false, false)
		require.NoError(t, err)
		require.Equal(t, http.StatusForbidden, request(brokenID, "broken-metadata/notes.txt", true).Code)
	})
	t.Run("bypass mode follows the engine's remote decision", func(t *testing.T) {
		bypassID := NewSessionId()
		ls, err := s.createSession(bypassID, serverapi.CreateSessionRequest{Workspace: workspace, Model: "o:p/m", RemoteControl: new(true)}, false, false)
		require.NoError(t, err)
		ls.agent.engine.SetMode(permissions.ModeBypass)
		t.Cleanup(func() { ls.agent.engine.SetMode(permissions.ModeAuto) })
		out := request(bypassID, "AGENTS.md", true)
		decision := ls.agent.engine.DecideForOrigin("ReadFile", json.RawMessage(`{"Path":"AGENTS.md"}`), true, remoteCeiling())
		if decision.Allow && !decision.NeedsConfirm {
			require.Equal(t, http.StatusOK, out.Code, out.Body.String())
		} else {
			require.Equal(t, http.StatusForbidden, out.Code, out.Body.String())
		}
	})
	t.Run("active worktree with separate Git metadata", func(t *testing.T) {
		metadata := filepath.Join(workspace, "repository-metadata")
		testhome.Git(t, workspace, "init", "--separate-git-dir", metadata)
		testhome.WriteFile(t, filepath.Join(metadata, "notes.txt"), "Git metadata")
		require.Equal(t, http.StatusForbidden, request(id, "repository-metadata/notes.txt", true).Code)
		testhome.CommitEmpty(t, workspace, "initial commit")
		worktree := filepath.Join(fspath.Canonicalize(t.TempDir()), "worktree")
		testhome.Git(t, workspace, "worktree", "add", "--detach", worktree)
		testhome.WriteFile(t, filepath.Join(worktree, "AGENTS.md"), "worktree version")
		ls.agent.worktree.Store(&activeWorktree{Dir: worktree, Root: worktree})
		t.Cleanup(func() { ls.agent.worktree.Store(nil) })
		out := request(id, "AGENTS.md", true)
		require.Equal(t, http.StatusOK, out.Code, out.Body.String())
		require.Contains(t, out.Body.String(), "worktree version")

		testhome.Git(t, workspace, "worktree", "remove", "--force", worktree)
		testhome.WriteFile(t, filepath.Join(worktree, "AGENTS.md"), "replacement directory")
		require.Equal(t, http.StatusNotFound, request(id, "AGENTS.md", true).Code)
	})
	require.Equal(t, http.StatusNotFound, request(NewSessionId(), "AGENTS.md", true).Code)
	ls.agent.SetRemoteControl(false)
	require.Equal(t, http.StatusForbidden, request(id, "AGENTS.md", true).Code)
	require.Equal(t, http.StatusOK, request(id, "AGENTS.md", false).Code)
}
