package piko

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/chatcontent"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/pathfold"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

var errFileNotLinked = problem.Status(http.StatusForbidden, "only files in the session's workspace, or that its replies link to, can be opened")

type sessionFileInput struct {
	Id         string `path:"id"`
	Path       string `query:"path" required:"true" minLength:"1" maxLength:"4096" doc:"A path in the workspace, or the absolute or ~/ path of a file one of the session's replies links to."`
	RemoteUser string `header:"X-PW-User"`
}

// sessionFile answers a file's own bytes, whole or the range asked for.
func (s *appServer) sessionFile(ctx context.Context, input *sessionFileInput) (*huma.StreamResponse, error) {
	remote := input.RemoteUser != ""
	ls, err := s.liveOnly(input.Id)
	if err != nil {
		return nil, err
	}
	if remote && !ls.agent.RemoteControl() {
		return nil, mapSessionErr(errRemoteControlOff)
	}
	f, err := ls.agent.openSessionFile(ctx, input.Path, remote)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, errFileUnavailable
	}
	return &huma.StreamResponse{Body: func(hc huma.Context) {
		defer f.Close()
		r, w := humachi.Unwrap(hc)
		// Bytes of no named type: the client decides what it is safe to show them as, and compressRemote, which
		// would gzip a range of a text file as though it were the whole, passes them by.
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, "", info.ModTime(), f)
	}}, nil
}

// openSessionFile opens a file in the workspace, or one elsewhere that a reply of the session's links to.
func (a *Agent) openSessionFile(ctx context.Context, name string, remote bool) (*os.File, error) {
	f, err := a.openWorkspaceOrLinkedFile(ctx, name, remote)
	if err != nil {
		return nil, err
	}
	secret, err := fileHoldsPrivateKey(ctx, f)
	if err == nil && !secret {
		return f, nil
	}
	f.Close()
	switch {
	case secret:
		return nil, errPrivateKey
	case ctx.Err() != nil:
		return nil, ctx.Err()
	}
	return nil, errFileUnavailable
}

func (a *Agent) openWorkspaceOrLinkedFile(ctx context.Context, name string, remote bool) (*os.File, error) {
	path, ok := localFilePath(name)
	if !ok {
		return a.openCurrentWorkspaceFile(ctx, name, remote)
	}
	if strings.ContainsFunc(path, unicode.IsControl) {
		return nil, problem.Status(http.StatusUnprocessableEntity, "expected a file path on this machine")
	}
	f, inside, err := a.openInWorkspace(ctx, path, remote)
	if inside && !errors.Is(err, errFileUnavailable) {
		return f, err
	}
	// Before anything looks the path up: an unlinked one must not reveal whether it exists, nor wait on a dead mount.
	linked, err := a.repliesLinkTo(path)
	switch {
	case err != nil:
		return nil, mapSessionErr(err)
	case !linked && inside:
		return nil, errFileUnavailable
	case !linked:
		return nil, errFileNotLinked
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, errFileUnavailable
	}
	return a.openLinkedFile(ctx, path, resolved, remote)
}

// openLinkedFile opens the file a reply links to as path, which resolves to resolved.
func (a *Agent) openLinkedFile(ctx context.Context, path, resolved string, remote bool) (*os.File, error) {
	if f, inside, err := a.openInWorkspace(ctx, resolved, remote); inside {
		return f, err
	}
	if a.linkedFileDenied(path, resolved, remote) {
		return nil, errFileDenied
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return nil, errFileUnavailable
	}
	defer root.Close()
	f, err := openPreviewFile(root, filepath.Base(resolved))
	if err != nil {
		return nil, err
	}
	spelled, err := openedPath(f, resolved)
	if err == nil && spelled == resolved {
		return f, nil
	}
	f.Close()
	if err != nil {
		return nil, errFileUnavailable
	}
	// Judged again by the name the filesystem gives it.
	return a.openLinkedFile(ctx, path, spelled, remote)
}

// openCurrentWorkspaceFile is openWorkspaceFile held to the worktree the session is in as it opens.
func (a *Agent) openCurrentWorkspaceFile(ctx context.Context, name string, remote bool) (*os.File, error) {
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return a.openWorkspaceFile(ctx, name, remote)
}

// openInWorkspace is openCurrentWorkspaceFile for an absolute path; inside is false for one outside that workspace.
func (a *Agent) openInWorkspace(ctx context.Context, path string, remote bool) (f *os.File, inside bool, err error) {
	a.worktreeMu.Lock()
	defer a.worktreeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	rel, inside := workspaceRel(a.cwd(), path)
	if !inside {
		return nil, false, nil
	}
	f, err = a.openWorkspaceFile(ctx, rel, remote)
	return f, true, err
}

// workspaceRel is path from the workspace, slash-separated; ok is false outside it. Another case of the workspace's
// name counts only where the filesystem takes it for the same folder.
func workspaceRel(workspace, path string) (rel string, ok bool) {
	if !filepath.IsAbs(workspace) {
		return "", false
	}
	root := strings.TrimSuffix(workspace, string(filepath.Separator))
	if len(path) <= len(root)+1 || !fspath.UnderRoot(path, root) {
		return "", false
	}
	if !strings.HasPrefix(path, root) {
		named, err := os.Stat(path[:len(root)])
		if err != nil {
			return "", false
		}
		if info, err := os.Stat(workspace); err != nil || !os.SameFile(named, info) {
			return "", false
		}
	}
	return filepath.ToSlash(path[len(root)+1:]), true
}

// linkedFileDenied holds a file outside the workspace to what previewDenied holds one inside it to, as linked and as resolved.
func (a *Agent) linkedFileDenied(path, resolved string, remote bool) bool {
	workspace := a.cwd()
	home, _ := os.UserHomeDir()
	for _, p := range []string{path, resolved} {
		// From the workspace or the home folder, so that a hidden folder above it hides nothing in it.
		shown, inside := workspaceRel(workspace, p)
		if !inside {
			parts, _ := homeParts(home, p)
			shown = strings.Join(parts, "/")
		}
		if a.privateFile(p, shown) || workspaceCredentialDirectory(filepath.Dir(p)) || privateSystemPath(runtime.GOOS, home, p) || a.readRefused(workspace, path, resolved, p, remote) {
			return true
		}
	}
	return false
}

func pathParts(p string) []string {
	return strings.FieldsFunc(filepath.ToSlash(p), func(r rune) bool { return r == '/' })
}

// partsUnder compares names folded, as a case-insensitive filesystem reads them.
func partsUnder(parts []string, root ...string) bool {
	return len(parts) >= len(root) && slices.EqualFunc(parts[:len(root)], root, func(a, b string) bool { return pathfold.Fold(a) == pathfold.Fold(b) })
}

// homeParts are p's parts from the home folder, or all of them when it is elsewhere.
func homeParts(home, p string) (parts []string, inHome bool) {
	parts = pathParts(p)
	if home == "" {
		return parts, false
	}
	for _, h := range []string{home, fspath.CanonicalizeAncestor(home)} {
		if root := pathParts(h); partsUnder(parts, root...) {
			return parts[len(root):], true
		}
	}
	return parts, false
}

// privateSystemPath reports a path where an operating system keeps processes' secrets or apps' private data, such as
// keychains and browser profiles, under names that aren't hidden.
func privateSystemPath(goos, home, p string) bool {
	if goos != "windows" {
		parts := pathParts(p)
		if partsUnder(parts, "private") {
			parts = parts[1:]
		}
		if partsUnder(parts, "var", "run") {
			parts = parts[1:]
		}
		if partsUnder(parts, "proc") || partsUnder(parts, "sys") || partsUnder(parts, "dev") {
			return true
		}
		// Removable drives mount under /run/media.
		if partsUnder(parts, "run") && !partsUnder(parts, "run", "media") {
			return true
		}
		if goos == "darwin" && partsUnder(parts, "Library", "Keychains") {
			return true
		}
	}
	parts, inHome := homeParts(home, p)
	if !inHome {
		return false
	}
	switch goos {
	case "darwin":
		// The two folders of ~/Library that hold the user's own documents.
		return partsUnder(parts, "Library") && !partsUnder(parts, "Library", "Mobile Documents") && !partsUnder(parts, "Library", "CloudStorage")
	case "windows":
		return partsUnder(parts, "AppData")
	}
	return partsUnder(parts, "snap")
}

// repliesLinkTo reports whether a reply of the session's, those compaction took out included, links to the file at path.
func (a *Agent) repliesLinkTo(path string) (bool, error) {
	if repliesLinkTo(a.snapshotTranscript(), path) {
		return true, nil
	}
	if !a.Compacted() {
		return false, nil
	}
	var compacted compactionLog
	_, entries, _, _, err := readSessionEntries(a.SessionId(), &compacted)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	for _, span := range compacted.spans {
		entries = append(entries, span.messages...)
	}
	return repliesLinkTo(entriesToTranscriptMessages(entries), path), nil
}

func repliesLinkTo(messages []parallelworks.ChatMessage, path string) bool {
	for _, m := range slices.Backward(messages) {
		if m.Role == "assistant" && messageDisplayKind(m) == "" && markdownLinksTo(chatcontent.Text(m.Content), path) {
			return true
		}
	}
	return false
}

func markdownLinksTo(markdown, path string) bool {
	if !strings.Contains(markdown, "]") {
		return false
	}
	found := false
	_ = ast.Walk(goldmark.DefaultParser().Parse(text.NewReader([]byte(markdown))), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if link, ok := n.(*ast.Link); ok && entering && linksTo(link.Destination, path) {
			found = true
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return found
}

// linkedLine is the line models put after a file's name in a link, as in main.go:42.
var linkedLine = regexp.MustCompile(`:\d+(?:[:-]\d+)*$`)

// linksTo takes a destination as the parser leaves it, its Markdown escapes unread. Each # starts the fragment or is in the path.
func linksTo(destination []byte, path string) bool {
	named := string(util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(destination))))
	for {
		if destinationNames(named, path) {
			return true
		}
		hash := strings.LastIndexByte(named, '#')
		if hash < 0 {
			return false
		}
		named = named[:hash]
	}
}

func destinationNames(destination, path string) bool {
	if scheme, rest, ok := strings.Cut(destination, "://"); ok {
		host, file, _ := strings.Cut(rest, "/")
		if !strings.EqualFold(scheme, "file") || host != "" && !strings.EqualFold(host, "localhost") {
			return false
		}
		destination = "/" + file
		if runtime.GOOS == "windows" {
			destination = file
		}
	}
	if decoded, err := url.PathUnescape(destination); err == nil {
		destination = decoded
	}
	for _, name := range []string{destination, linkedLine.ReplaceAllString(destination, "")} {
		linked, ok := localFilePath(name)
		if !ok || filepath.Base(linked) != filepath.Base(path) {
			continue
		}
		// The same file can be linked through a folder that is itself a link, such as a home or /tmp.
		if linked == path || fspath.CanonicalizeAncestor(linked) == fspath.CanonicalizeAncestor(path) {
			return true
		}
	}
	return false
}

// localFilePath is the clean absolute path an absolute or ~/ name gives. ok is false for a name relative to the workspace,
// and on Windows for any but a drive's path: looking up \\host\share or \??\UNC\host signs in to the host it names.
func localFilePath(name string) (path string, ok bool) {
	if rest, found := strings.CutPrefix(name, "~/"); found {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		return filepath.Join(home, filepath.FromSlash(rest)), true
	}
	path = filepath.Clean(filepath.FromSlash(name))
	volume := filepath.VolumeName(path)
	return path, filepath.IsAbs(path) && (volume == "" || len(volume) == 2 && volume[1] == ':')
}

// fileHoldsPrivateKey reads a file to its end, since a log can hold a key anywhere in it, unless it is of a known binary
// format, such as a video, which a player reads a range at a time.
func fileHoldsPrivateKey(ctx context.Context, f *os.File) (bool, error) {
	r := bufio.NewReaderSize(io.NewSectionReader(f, 0, math.MaxInt64), 64<<10)
	head, err := r.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	// Java keystores.
	if bytes.HasPrefix(head, []byte("\xfe\xed\xfe\xed")) || bytes.HasPrefix(head, []byte("\xce\xce\xce\xce")) {
		return true, nil
	}
	// Text can open like a format, as BM does a bitmap, but only a binary file holds a zero too. ftyp opens the videos and
	// pictures DetectContentType doesn't know.
	if format := http.DetectContentType(head); isBinary(head) && (!strings.HasPrefix(format, "text/") && format != "application/octet-stream" || bytes.HasPrefix(head[min(4, len(head)):], []byte("ftyp"))) {
		return false, nil
	}
	for lineStart := true; ; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		line, err := r.ReadSlice('\n')
		if lineStart {
			// UTF-16 puts a zero beside each ASCII character, and either encoding can open with a byte order mark.
			if bytes.IndexByte(line, 0) >= 0 {
				line = bytes.ReplaceAll(line, []byte{0}, nil)
			}
			if holdsPrivateKey(bytes.TrimLeftFunc(line, func(r rune) bool { return r == '\ufeff' || r == unicode.ReplacementChar })) {
				return true, nil
			}
		}
		// A line longer than the buffer arrives in pieces, of which only the first can open a key.
		lineStart = err == nil
		switch {
		case errors.Is(err, io.EOF):
			return false, nil
		case err != nil && !errors.Is(err, bufio.ErrBufferFull):
			return false, err
		}
	}
}
