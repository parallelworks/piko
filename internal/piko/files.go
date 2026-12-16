package piko

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/serverapi"
)

const (
	maxSessionFileBytes = 2 << 30
	maxFileNameRunes    = 100
	// maxFileNameBytes leaves room for the number in the 255 bytes Linux allows a name.
	maxFileNameBytes = 200
)

var (
	errFileQuota    = pasteRefused("this session's files already hold %d GiB; start a new session to attach more", maxSessionFileBytes>>30)
	errFileTooLarge = problem.Status(http.StatusRequestEntityTooLarge, fmt.Sprintf("file exceeds the %dMiB attachment limit", serverapi.MaxFileBytes>>20)).WithCause(errInvalidRequest)
	errFileEmpty    = pasteRefused("file data is required")
	attachedFileRe  = regexp.MustCompile(`^file-(\d+)-`)
	// attachedFilePathRe finds the file-N- of a saved file a message names by path.
	attachedFilePathRe = regexp.MustCompile(`code-files[/\\][^/\\\s"]+[/\\](file-\d+-)`)
)

// attachedFileName is name as one safe path element, keeping its extension when it is cut short.
func attachedFileName(name string) string {
	name = strings.TrimSpace(path.Base(strings.ReplaceAll(name, `\`, "/")))
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/:*?"<>|`, r) {
			return '_'
		}
		return r
	}, strings.ToValidUTF8(name, "_"))
	if utf8.RuneCountInString(name) <= maxFileNameRunes && len(name) <= maxFileNameBytes {
		return name
	}
	ext := path.Ext(name)
	if utf8.RuneCountInString(ext) > maxFileNameRunes/4 {
		ext = ""
	}
	stem := name[:len(name)-len(ext)]
	runes, size, end := utf8.RuneCountInString(ext), len(ext), 0
	for i, r := range stem {
		if runes == maxFileNameRunes || size+utf8.RuneLen(r) > maxFileNameBytes {
			break
		}
		runes, size, end = runes+1, size+utf8.RuneLen(r), i+utf8.RuneLen(r)
	}
	return stem[:end] + ext
}

// SaveFileAttachment streams body into the session's next numbered file, which the agent's tools read without asking.
func (a *Agent) SaveFileAttachment(name string, body io.Reader) (serverapi.FileUploadResponse, error) {
	f, saved, room, err := a.reserveAttachedFile(attachedFileName(name))
	if err != nil {
		return serverapi.FileUploadResponse{}, err
	}
	limit := min(int64(serverapi.MaxFileBytes), room)
	n, err := io.Copy(f, io.LimitReader(body, limit+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	switch {
	case err != nil:
	case n == 0:
		err = errFileEmpty
	case n > limit && limit < serverapi.MaxFileBytes:
		err = errFileQuota
	case n > limit:
		err = errFileTooLarge
	}
	if err != nil {
		_ = os.Remove(saved)
		return serverapi.FileUploadResponse{}, err
	}
	return serverapi.FileUploadResponse{Path: saved, Bytes: n}, nil
}

// reserveAttachedFile creates the session's next file-N-name and reports how much more its files may hold.
func (a *Agent) reserveAttachedFile(name string) (*os.File, string, int64, error) {
	a.fileMu.Lock()
	defer a.fileMu.Unlock()
	session := a.pasteSession()
	dir, err := appdirs.CachePath("code-files", session)
	if err != nil {
		return nil, "", 0, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, "", 0, err
	}
	last, held := 0, int64(0)
	for _, e := range entries {
		m := attachedFileRe.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		if n, _ := strconv.Atoi(m[1]); n > last {
			last = n
		}
		if info, err := e.Info(); err == nil {
			held += info.Size()
		}
	}
	if held >= maxSessionFileBytes {
		return nil, "", 0, errFileQuota
	}
	saved, err := appdirs.CacheFile("code-files", session, fmt.Sprintf("file-%d-%s", last+1, name))
	if err != nil {
		return nil, "", 0, err
	}
	f, err := os.OpenFile(saved, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, "", 0, err
	}
	return f, saved, maxSessionFileBytes - held, nil
}
