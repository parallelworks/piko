package piko

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/serverapi"
)

const (
	maxSessionFileBytes = 2 << 30
	maxFileNameRunes    = 100
	// maxFileNameBytes leaves room in the 255 bytes Linux allows a name for the number and the partial file's marks.
	maxFileNameBytes = 200
)

var (
	errFileQuota    = pasteRefused("this session's files already hold %d GiB; start a new session to attach more", maxSessionFileBytes>>30)
	errFileTooLarge = problem.Status(http.StatusRequestEntityTooLarge, fmt.Sprintf("file exceeds the %dMiB attachment limit", serverapi.MaxFileBytes>>20)).WithCause(errInvalidRequest)
	errFileEmpty    = pasteRefused("file data is required")
	errFileTimeout  = problem.Status(http.StatusRequestTimeout, fmt.Sprintf("the file did not arrive within %d minutes", int(serverapi.FileUploadTimeout/time.Minute))).WithCause(errInvalidRequest)
	attachedFileRe  = regexp.MustCompile(`^file-(\d+)-`)
	// partialFileRe is a file still arriving, kept apart from the name its message will use until it is whole.
	partialFileRe = regexp.MustCompile(`^\.file-(\d+)-.*\.part$`)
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

// attachedFileUpload is a file arriving under its partial name.
type attachedFileUpload struct {
	a       *Agent
	f       *os.File
	partial string
	saved   string
}

// Write counts p against the session's quota before writing it, so files arriving at once share the room.
func (up *attachedFileUpload) Write(p []byte) (int, error) {
	a := up.a
	a.fileMu.Lock()
	if a.fileHeld+int64(len(p)) > maxSessionFileBytes {
		a.fileMu.Unlock()
		return 0, errFileQuota
	}
	a.fileHeld += int64(len(p))
	a.fileUploads[up.partial] += int64(len(p))
	a.fileMu.Unlock()
	return up.f.Write(p)
}

// uploadBody keeps what reading the body failed with, which io.Copy's error does not tell from a write's.
type uploadBody struct {
	io.Reader
	err error
}

func (b *uploadBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}
	return n, err
}

// SaveFileAttachment streams body into the session's next numbered file, which the agent's tools read without asking.
func (a *Agent) SaveFileAttachment(name string, body io.Reader) (serverapi.FileUploadResponse, error) {
	up, err := a.reserveAttachedFile(attachedFileName(name))
	if err != nil {
		return serverapi.FileUploadResponse{}, err
	}
	read := &uploadBody{Reader: body}
	n, err := io.Copy(up, io.LimitReader(read, serverapi.MaxFileBytes+1))
	if closeErr := up.f.Close(); err == nil {
		err = closeErr
	}
	switch {
	case err != nil:
		if timeout, ok := errors.AsType[net.Error](read.err); ok && timeout.Timeout() {
			err = errFileTimeout
		}
	case n == 0:
		err = errFileEmpty
	case n > serverapi.MaxFileBytes:
		err = errFileTooLarge
	}
	if err := a.finishAttachedFile(up, err); err != nil {
		return serverapi.FileUploadResponse{}, err
	}
	return serverapi.FileUploadResponse{Path: up.saved, Bytes: n}, nil
}

// reserveAttachedFile creates the session's next file under its partial name and measures what the session's files hold.
func (a *Agent) reserveAttachedFile(name string) (*attachedFileUpload, error) {
	a.fileMu.Lock()
	defer a.fileMu.Unlock()
	session := a.pasteSession()
	dir, err := appdirs.CachePath("code-files", session)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	last, held := 0, int64(0)
	for _, e := range entries {
		m := attachedFileRe.FindStringSubmatch(e.Name())
		partial := m == nil
		if partial {
			m = partialFileRe.FindStringSubmatch(e.Name())
		}
		if m == nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		file := filepath.Join(dir, e.Name())
		_, arriving := a.fileUploads[file]
		// Every upload ends within FileUploadTimeout, so an older partial file is what a stopped daemon left.
		if partial && !arriving && time.Since(info.ModTime()) > serverapi.FileUploadTimeout {
			_ = os.Remove(file)
			continue
		}
		if n, _ := strconv.Atoi(m[1]); n > last {
			last = n
		}
		if !arriving {
			held += info.Size()
		}
	}
	for _, written := range a.fileUploads {
		held += written
	}
	if held >= maxSessionFileBytes {
		return nil, errFileQuota
	}
	base := fmt.Sprintf("file-%d-%s", last+1, name)
	saved, err := appdirs.CacheFile("code-files", session, base)
	if err != nil {
		return nil, err
	}
	up := &attachedFileUpload{a: a, partial: filepath.Join(dir, "."+base+".part"), saved: saved}
	if up.f, err = os.OpenFile(up.partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
		return nil, err
	}
	if a.fileUploads == nil {
		a.fileUploads = map[string]int64{}
	}
	a.fileUploads[up.partial] = 0
	a.fileHeld = held
	return up, nil
}

// finishAttachedFile gives a whole file the name its message will use, or removes what arrived of one refused.
func (a *Agent) finishAttachedFile(up *attachedFileUpload, err error) error {
	a.fileMu.Lock()
	defer a.fileMu.Unlock()
	if err == nil {
		err = os.Rename(up.partial, up.saved)
	}
	if err != nil {
		_ = os.Remove(up.partial)
		a.fileHeld -= a.fileUploads[up.partial]
	}
	delete(a.fileUploads, up.partial)
	return err
}
