package piko

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/serverapi"
)

const maxWorkspacePreviewBytes = 256 << 10

type workspaceFilePreviewInput struct {
	Id         string `path:"id"`
	Path       string `query:"path" required:"true" maxLength:"4096"`
	RemoteUser string `header:"X-PW-User"`
}

type workspaceFilePreviewOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         serverapi.WorkspaceFilePreview
}

func (s *appServer) workspaceFilePreview(ctx context.Context, input *workspaceFilePreviewInput) (*workspaceFilePreviewOutput, error) {
	remote := input.RemoteUser != ""
	ls, err := s.liveOnly(input.Id)
	if err != nil {
		return nil, err
	}
	a := ls.agent
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if remote {
		if !a.RemoteControl() {
			return nil, mapSessionErr(errRemoteControlOff)
		}
	}
	content, err := a.readWorkspacePreview(ctx, input.Path, remote)
	if err != nil {
		return nil, err
	}
	return &workspaceFilePreviewOutput{
		CacheControl: "no-store",
		Body:         serverapi.WorkspaceFilePreview{Content: content},
	}, nil
}

func (a *Agent) readWorkspacePreview(ctx context.Context, name string, remote bool) (string, error) {
	rel, err := filepath.Localize(name)
	if err != nil || rel == "." || strings.ContainsAny(name, `\:`) || strings.ContainsFunc(name, unicode.IsControl) {
		return "", problem.Status(http.StatusUnprocessableEntity, "expected a relative workspace file path")
	}
	workspace := a.cwd()
	unavailable := problem.Status(http.StatusNotFound, "no readable file at that path in this session")
	if !filepath.IsAbs(workspace) {
		return "", unavailable
	}
	// Git names the metadata directories; reading the .git entry covers a separate git-dir when git itself fails.
	roots := workspacePreviewGitRoots(ctx, workspace)
	metadata := append(roots, gitguard.MetadataRoots(filepath.Join(workspace, ".git"))...)
	if wt := a.worktree.Load(); wt != nil {
		if !pathWithin(wt.Root, workspace) || lostWorktree(ctx, wt.SessionWorktree, a.workspace) != "" {
			return "", unavailable
		}
		if !wt.Hook {
			original := workspacePreviewGitRoots(ctx, a.workspace)
			if len(original) != 2 || len(roots) != 2 || gitRoot(ctx, workspace) != wt.Root || original[1] != roots[1] {
				return "", unavailable
			}
		}
	}
	path := filepath.Join(workspace, rel)
	if fspath.UnderAnyRoot(path, metadata) || a.previewDenied(workspace, path, rel, remote) {
		return "", problem.Status(http.StatusForbidden, "the session does not allow previewing this file")
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return "", unavailable
	}
	defer root.Close()
	if !sameRootDirectory(root, workspace) {
		return "", unavailable
	}
	return readWorkspacePreviewFile(root, rel, unavailable)
}

func workspacePreviewGitRoots(ctx context.Context, workspace string) []string {
	out, err := runGitCmd(ctx, workspace, "rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		return nil
	}
	dir, common, ok := strings.Cut(strings.TrimRight(out, "\r\n"), "\n")
	dir = strings.TrimSuffix(dir, "\r")
	if !ok || !filepath.IsAbs(dir) || !filepath.IsAbs(common) {
		return nil
	}
	return []string{fspath.CanonicalizeAncestor(dir), fspath.CanonicalizeAncestor(common)}
}

func (a *Agent) previewDenied(workspace, path, rel string, remote bool) bool {
	if a.isolation().blocks(path) || gitguard.InGitDir(path) || fspath.UnderAnyRoot(path, userSettingsRoots("")) || privatePreviewPath(rel) || workspaceCredentialDirectory(workspace) {
		return true
	}
	rules := append(newPathDenials(a.engine, workspace), newPathAsks(a.engine, workspace)...)
	if _, _, found := rules.match(accessRead, path, path); found {
		return true
	}
	args, _ := json.Marshal(readFileArgs{Path: rel})
	decision := a.engine.DecideForOrigin("ReadFile", args, remote, remoteCeiling())
	return !decision.Allow || decision.NeedsConfirm
}

func workspaceCredentialDirectory(workspace string) bool {
	parts := strings.Split(filepath.ToSlash(workspace), "/")
	for i, part := range parts {
		switch strings.ToLower(part) {
		case ".ssh", ".gnupg", ".aws", ".azure", ".docker", ".kube", ".password-store", ".secrets", ".codex", "gcloud":
			return true
		case "gh":
			// gh stores its login under ~/.config/gh; a bare gh directory is an ordinary name.
			if i > 0 && strings.EqualFold(parts[i-1], ".config") {
				return true
			}
		}
	}
	return false
}

func privatePreviewPath(rel string) bool {
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if strings.HasPrefix(part, ".") && !strings.EqualFold(part, ".github") {
			return true
		}
	}
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".key", ".pem", ".p12", ".pfx", ".jks", ".kdbx", ".ppk":
		return true
	}
	switch strings.ToLower(filepath.Base(rel)) {
	case "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "id_ecdsa_sk", "id_ed25519_sk":
		return true
	}
	return false
}

func openPreviewParent(root *os.Root, dir string, unavailable error) (_ *os.Root, err error) {
	parent, err := root.OpenRoot(".")
	if err != nil {
		return nil, unavailable
	}
	defer func() {
		if err != nil {
			parent.Close()
		}
	}()
	for part := range strings.SplitSeq(filepath.Clean(dir), string(filepath.Separator)) {
		if part == "." {
			continue
		}
		info, err := parent.Lstat(part)
		if err != nil || !info.IsDir() {
			return nil, unavailable
		}
		next, err := parent.OpenRoot(part)
		if err != nil {
			return nil, unavailable
		}
		parent.Close()
		parent = next
		opened, err := parent.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			return nil, unavailable
		}
		if _, err := parent.Lstat(".git"); !errors.Is(err, os.ErrNotExist) {
			return nil, unavailable
		}
	}
	return parent, nil
}

func readWorkspacePreviewFile(root *os.Root, rel string, unavailable error) (string, error) {
	dir, name := filepath.Split(rel)
	parent, err := openPreviewParent(root, dir, unavailable)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	info, err := parent.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return "", unavailable
	}
	tooLarge := problem.Status(http.StatusRequestEntityTooLarge, "the file is too large to preview")
	if info.Size() > maxWorkspacePreviewBytes {
		return "", tooLarge
	}
	// Nonblocking open keeps a replaced regular file from turning the request into a FIFO wait.
	f, err := parent.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", unavailable
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) || !singlePreviewLink(f, opened) {
		return "", unavailable
	}
	// Check the opened file against the canonical spelling; Windows short names are aliases too.
	path := filepath.Join(root.Name(), rel)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return "", unavailable
	}
	verifiedParent, err := openPreviewParent(root, dir, unavailable)
	if err != nil {
		return "", err
	}
	current, err := verifiedParent.Lstat(name)
	verifiedParent.Close()
	if err != nil || !os.SameFile(current, opened) || !sameRootDirectory(root, root.Name()) {
		return "", unavailable
	}
	data, err := io.ReadAll(io.LimitReader(f, maxWorkspacePreviewBytes+1))
	if err != nil {
		return "", unavailable
	}
	if len(data) > maxWorkspacePreviewBytes {
		return "", tooLarge
	}
	if !utf8.Valid(data) || isBinary(data) {
		return "", problem.Status(http.StatusUnsupportedMediaType, "the file is not UTF-8 text")
	}
	for line := range bytes.Lines(data) {
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, []byte("-----BEGIN ")) && (bytes.HasSuffix(line, []byte("PRIVATE KEY-----")) || bytes.Equal(line, []byte("-----BEGIN PGP PRIVATE KEY BLOCK-----"))) || bytes.HasPrefix(line, []byte("PuTTY-User-Key-File-")) {
			return "", problem.Status(http.StatusForbidden, "private keys cannot be previewed")
		}
	}
	return string(data), nil
}
