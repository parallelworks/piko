package piko

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
)

// uploadFile is a file that BrowserUpload puts into a page.
type uploadFile struct {
	name string
	// from is where the file comes from, as the prompt shows it.
	from string
	data []byte
}

// maxUploadBytes is the most that one BrowserUpload puts into a page.
const maxUploadBytes = 10 << 20

// uploadFiles reads the files that the call names: paths with the checks that reading a file has, or a screenshot that
// piko keeps. The model reads a denial; an error refuses the call.
func (t *browserTool) uploadFiles(ctx context.Context, b *browserSession, session string, raw json.RawMessage, in browserInput) ([]uploadFile, string, error) {
	switch {
	case t.host.browserSubagent():
		return nil, "", errors.New("a subagent can't upload files; the main session can")
	case (in.Ref == "") == (in.Coordinate == nil):
		return nil, "", errors.New("give ref, for a file input, or coordinate, to drop the files there")
	case (len(in.Paths) == 0) == (in.Screenshot == 0):
		return nil, "", errors.New("give paths, or the number of a screenshot")
	case in.Screenshot != 0:
		shot, ok := b.shot(session, in.Screenshot)
		if !ok {
			return nil, "", fmt.Errorf("piko keeps only the session's last %d screenshots, and screenshot %d isn't one: take a new one", keptShots, in.Screenshot)
		}
		ext := ".png"
		if http.DetectContentType(shot.data) == "image/jpeg" {
			ext = ".jpg"
		}
		// The page sees the name, so the prompt shows it.
		name := safeFileName(in.Filename, fmt.Sprintf("screenshot-%d", shot.n)) + ext
		return []uploadFile{{name: name, from: fmt.Sprintf("screenshot %d of %s as %s", shot.n, shot.site, name), data: shot.data}}, "", nil
	}
	var files []uploadFile
	total := 0
	for _, path := range in.Paths {
		resolved, deny, err := t.readablePath(ctx, raw, path)
		if deny != "" || err != nil {
			return nil, deny, err
		}
		if credentialPath(path) || credentialPath(resolved) {
			return nil, "", fmt.Errorf("%s holds credentials, which piko never puts into a page", path)
		}
		data, err := readUpload(t.workspace, resolved, maxUploadBytes-total)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", path, err)
		}
		total += len(data)
		files = append(files, uploadFile{name: filepath.Base(resolved), from: resolved, data: data})
	}
	return files, "", nil
}

// readablePath resolves path, and checks it as ReadFile does: deny rules, ask rules, and a folder outside the
// workspace that the session may read.
func (t *browserTool) readablePath(ctx context.Context, raw json.RawMessage, path string) (resolved, deny string, err error) {
	resolved, err = ResolveSandboxedPath(t.workspace, path)
	if deny := t.readAccess.denyPath(t.workspace, accessRead, path, resolved); deny != "" {
		return "", deny, nil
	}
	deny, escaped, err := t.readAccess.askPath(ctx, t.name, raw, t.workspace, accessRead, path, resolved, err)
	if deny != "" || err != nil {
		return "", deny, err
	}
	if escaped != nil {
		if deny, err := t.readAccess.authorize(ctx, t.name, raw, resolved, accessRead); deny != "" || err != nil {
			return "", deny, err
		}
	}
	return resolved, "", nil
}

// readUpload reads the regular file at resolved, if it holds at most room bytes.
func readUpload(workspace, resolved string, room int) ([]byte, error) {
	f, err := openReadFile(workspace, "", resolved)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a file")
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(room)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > room {
		return nil, errors.New("the files come to more than 10 MB, the most that one upload sends")
	}
	return data, nil
}

// credentialPath reports whether path names a file that holds credentials, which no upload sends.
func credentialPath(path string) bool {
	lower := strings.ToLower(filepath.ToSlash(path))
	base := filepath.Base(lower)
	switch {
	case base == ".env", strings.HasPrefix(base, ".env."):
		return true
	case slices.Contains(credentialExts, filepath.Ext(base)), slices.Contains(credentialFiles, base):
		return true
	case strings.HasPrefix(base, "id_rsa"), strings.HasPrefix(base, "id_ecdsa"), strings.HasPrefix(base, "id_ed25519"), strings.HasPrefix(base, "id_dsa"):
		return true
	}
	return slices.ContainsFunc(credentialDirs, func(dir string) bool { return strings.Contains("/"+lower+"/", "/"+dir+"/") })
}

var (
	credentialExts  = []string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore"}
	credentialFiles = []string{".netrc", "_netrc", ".git-credentials", ".npmrc", ".pypirc", ".pgpass", "credentials.json"}
	credentialDirs  = []string{".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", "gcloud"}
)

// uploadInput is what the extension reads for an upload: the target that the prompt showed, and each file's name and
// type, in the order that the call sends their contents.
func uploadInput(in browserInput) (json.RawMessage, [][]byte, error) {
	type file struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	fwd := struct {
		Ref        string    `json:"ref,omitempty"`
		Coordinate []float64 `json:"coordinate,omitempty"`
		Files      []file    `json:"files"`
	}{Ref: in.Ref, Coordinate: in.Coordinate}
	var contents [][]byte
	for _, f := range in.files {
		kind, _, _ := strings.Cut(cmp.Or(mime.TypeByExtension(filepath.Ext(f.name)), http.DetectContentType(f.data)), ";")
		fwd.Files = append(fwd.Files, file{Name: f.name, Type: kind})
		contents = append(contents, f.data)
	}
	raw, err := json.Marshal(fwd)
	return raw, contents, err
}

// sizeText is n bytes as a person reads them.
func sizeText(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
