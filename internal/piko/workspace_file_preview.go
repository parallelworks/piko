package piko

import (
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
		if err := ls.refuseRemoteDrive(true); err != nil {
			return nil, mapSessionErr(err)
		}
		if err := ls.refuseForeignOwner(); err != nil {
			return nil, mapSessionErr(err)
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
	ext := strings.ToLower(filepath.Ext(rel))
	if err != nil || strings.ContainsAny(name, `\:`) || strings.ContainsFunc(name, unicode.IsControl) || (ext != ".md" && ext != ".markdown") {
		return "", problem.Status(http.StatusUnprocessableEntity, "expected a relative Markdown file path")
	}
	workspace := a.cwd()
	unavailable := problem.Status(http.StatusNotFound, "no readable Markdown file at that path in this session")
	if !filepath.IsAbs(workspace) {
		return "", unavailable
	}
	if wt := a.worktree.Load(); wt != nil {
		if !pathWithin(wt.Root, workspace) || lostWorktree(ctx, wt.SessionWorktree, a.workspace) != "" {
			return "", unavailable
		}
		if !wt.Hook {
			main := mainCheckoutRoot(ctx, a.workspace)
			if main == "" || gitRoot(ctx, workspace) != wt.Root || mainCheckoutRoot(ctx, workspace) != main {
				return "", unavailable
			}
		}
	}
	path := filepath.Join(workspace, rel)
	if a.previewDenied(workspace, path, rel, remote) {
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

func (a *Agent) previewDenied(workspace, path, rel string, remote bool) bool {
	if a.isolation().blocks(path) || inGitDir(path) || underAnyRoot(path, userSettingsRoots("")) {
		return true
	}
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if strings.EqualFold(strings.TrimRight(part, ". "), ".agents") {
			return true
		}
	}
	rules := append(newPathDenials(a.engine, workspace), newPathAsks(a.engine, workspace)...)
	if _, _, found := rules.match(accessRead, path, path); found {
		return true
	}
	args, _ := json.Marshal(readFileArgs{Path: rel})
	decision := a.engine.DecideForOrigin("ReadFile", args, remote, remoteCeiling())
	return !decision.Allow || decision.NeedsConfirm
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
	tooLarge := problem.Status(http.StatusRequestEntityTooLarge, "the Markdown file is too large to preview")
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
		return "", problem.Status(http.StatusUnsupportedMediaType, "the Markdown file is not UTF-8 text")
	}
	return string(data), nil
}
