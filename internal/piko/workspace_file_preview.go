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
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/serverapi"
)

const maxWorkspacePreviewBytes = 256 << 10

var (
	errFileUnavailable = problem.Status(http.StatusNotFound, "no readable file at that path in this session")
	errFileDenied      = problem.Status(http.StatusForbidden, "the session does not allow previewing this file")
	errPrivateKey      = problem.Status(http.StatusForbidden, "private keys cannot be previewed")
)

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
	f, err := a.openWorkspaceFile(ctx, name, remote)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxWorkspacePreviewBytes+1))
	if err != nil {
		return "", errFileUnavailable
	}
	if len(data) > maxWorkspacePreviewBytes {
		return "", problem.Status(http.StatusRequestEntityTooLarge, "the file is too large to preview")
	}
	if !utf8.Valid(data) || isBinary(data) {
		return "", problem.Status(http.StatusUnsupportedMediaType, "the file is not UTF-8 text")
	}
	if holdsPrivateKey(data) {
		return "", errPrivateKey
	}
	return string(data), nil
}

// openWorkspaceFile opens a regular file the session lets its reader see, by its slash-separated path in the workspace.
func (a *Agent) openWorkspaceFile(ctx context.Context, name string, remote bool) (*os.File, error) {
	rel, err := filepath.Localize(name)
	if err != nil || rel == "." || strings.ContainsAny(name, `\:`) || strings.ContainsFunc(name, unicode.IsControl) {
		return nil, problem.Status(http.StatusUnprocessableEntity, "expected a relative workspace file path")
	}
	workspace := a.cwd()
	if !filepath.IsAbs(workspace) {
		return nil, errFileUnavailable
	}
	// Git names the metadata directories; reading the .git entry covers a separate git-dir when git itself fails.
	roots := workspacePreviewGitRoots(ctx, workspace)
	metadata := append(roots, gitguard.MetadataRoots(filepath.Join(workspace, ".git"))...)
	if wt := a.worktree.Load(); wt != nil {
		if !fspath.Within(wt.Root, workspace) || lostWorktree(ctx, wt.SessionWorktree, a.workspace) != "" {
			return nil, errFileUnavailable
		}
		if !wt.Hook {
			original := workspacePreviewGitRoots(ctx, a.workspace)
			if len(original) != 2 || len(roots) != 2 || gitrepo.Root(ctx, workspace) != wt.Root || original[1] != roots[1] {
				return nil, errFileUnavailable
			}
		}
	}
	path := filepath.Join(workspace, rel)
	if fspath.UnderAnyRoot(path, metadata) || a.previewDenied(workspace, path, rel, remote) {
		return nil, errFileDenied
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, errFileUnavailable
	}
	defer root.Close()
	if !sameRootDirectory(root, workspace) {
		return nil, errFileUnavailable
	}
	f, err := openPreviewFile(root, rel)
	if err != nil {
		return nil, err
	}
	spelled, err := openedPath(f, path)
	switch {
	case err != nil:
		err = errFileUnavailable
	case spelled != path && (fspath.UnderAnyRoot(spelled, metadata) || a.previewDenied(workspace, spelled, lastParts(spelled, rel), remote)):
		err = errFileDenied
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// lastParts is the end of path, as many parts of it as rel has.
func lastParts(path, rel string) string {
	parts := strings.Split(path, string(filepath.Separator))
	return filepath.Join(parts[max(0, len(parts)-1-strings.Count(rel, string(filepath.Separator))):]...)
}

func workspacePreviewGitRoots(ctx context.Context, workspace string) []string {
	out, err := gitrepo.Output(ctx, workspace, "rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir")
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
	home, _ := os.UserHomeDir()
	// A session started in the home folder has the system's private folders in its workspace; one started inside such a folder was given it.
	if privateSystemPath(runtime.GOOS, home, path) && !privateSystemPath(runtime.GOOS, home, workspace) {
		return true
	}
	return a.privateFile(path, rel) || workspaceCredentialDirectory(workspace) || a.readRefused(workspace, path, path, rel, remote)
}

// privateFile reports a file no preview shows, whatever the session's rules say; rel is the part of path whose hidden folders count.
func (a *Agent) privateFile(path, rel string) bool {
	return a.isolation().blocks(path) || gitguard.InGitDir(path) || fspath.UnderAnyRoot(path, pathguard.UserSettingsRoots("")) || privatePreviewPath(rel)
}

// readRefused reports a read the session's rules and mode wouldn't run unasked; name is the path as ReadFile would be given it.
func (a *Agent) readRefused(workspace, path, resolved, name string, remote bool) bool {
	rules := append(pathguard.Denials(a.engine, workspace), pathguard.Asks(a.engine, workspace)...)
	if _, _, found := rules.Match(pathguard.Read, path, resolved); found {
		return true
	}
	args, _ := json.Marshal(readFileArgs{Path: name})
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
	case ".key", ".pem", ".p8", ".p12", ".pfx", ".pkcs12", ".jks", ".jceks", ".keystore", ".der", ".kdbx", ".ppk":
		return true
	}
	switch strings.ToLower(filepath.Base(rel)) {
	case "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "id_ecdsa_sk", "id_ed25519_sk":
		return true
	}
	return false
}

func openPreviewParent(root *os.Root, dir string) (_ *os.Root, err error) {
	parent, err := root.OpenRoot(".")
	if err != nil {
		return nil, errFileUnavailable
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
			return nil, errFileUnavailable
		}
		next, err := parent.OpenRoot(part)
		if err != nil {
			return nil, errFileUnavailable
		}
		parent.Close()
		parent = next
		opened, err := parent.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			return nil, errFileUnavailable
		}
		if _, err := parent.Lstat(".git"); !errors.Is(err, os.ErrNotExist) {
			return nil, errFileUnavailable
		}
	}
	return parent, nil
}

// openPreviewFile opens root's regular file at rel, reached through no link and with no other name.
func openPreviewFile(root *os.Root, rel string) (_ *os.File, err error) {
	dir, name := filepath.Split(rel)
	parent, err := openPreviewParent(root, dir)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	info, err := parent.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errFileUnavailable
	}
	// Nonblocking open keeps a replaced regular file from turning the request into a FIFO wait.
	// Tried once, as the caller can hold worktreeMu, which every turn takes as it starts.
	f, err := regularfile.OpenUnchecked(regularfile.NoWait, func(flag int) (*os.File, error) { return parent.OpenFile(name, flag, 0) })
	if err != nil {
		return nil, errFileUnavailable
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) || !singlePreviewLink(f, opened) {
		return nil, errFileUnavailable
	}
	// Check the opened file against the canonical spelling; Windows short names are aliases too.
	path := filepath.Join(root.Name(), rel)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, errFileUnavailable
	}
	verifiedParent, err := openPreviewParent(root, dir)
	if err != nil {
		return nil, err
	}
	current, err := verifiedParent.Lstat(name)
	verifiedParent.Close()
	if err != nil || !os.SameFile(current, opened) || !sameRootDirectory(root, root.Name()) {
		return nil, errFileUnavailable
	}
	return f, nil
}

func holdsPrivateKey(data []byte) bool {
	for line := range bytes.Lines(data) {
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, []byte("-----BEGIN ")) && (bytes.HasSuffix(line, []byte("PRIVATE KEY-----")) || bytes.Equal(line, []byte("-----BEGIN PGP PRIVATE KEY BLOCK-----"))) || bytes.HasPrefix(line, []byte("PuTTY-User-Key-File-")) {
			return true
		}
	}
	return false
}
