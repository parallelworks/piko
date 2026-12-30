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
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/serverapi"
	"golang.org/x/text/unicode/norm"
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
	// attachedFilePathRe finds the session and file-N- of a saved file a message names by path.
	attachedFilePathRe = regexp.MustCompile(`code-files[/\\]([^/\\\s"]+)[/\\](file-\d+-)`)
)

// attachedFileRefused is a character a saved name holds as _. Besides what Windows refuses: a quoted attribute naming
// the path would escape & and ', a command run on the file would expand $ and ` inside the double quotes around its
// path, and a line break or a bidi control would change how the path reads, and the line after it, where it is shown.
func attachedFileRefused(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Bidi_Control) || strings.ContainsRune("/\\:*?\"<>|&'$`", r)
}

// attachedFileName is name as one safe path element, keeping its extension when it is cut short.
func attachedFileName(name string) string {
	// Composed, as a reader that normalizes text, such as a model's tokenizer, reads and writes it.
	name = norm.NFC.String(strings.ToValidUTF8(name, "_"))
	name = strings.TrimSpace(path.Base(strings.ReplaceAll(name, `\`, "/")))
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	name = strings.Map(func(r rune) rune {
		// A reader that also folds compatibility forms reads a fullwidth ＄ as $.
		if attachedFileRefused(r) || (r >= utf8.RuneSelf && strings.ContainsFunc(norm.NFKD.String(string(r)), attachedFileRefused)) {
			return '_'
		}
		return r
	}, name)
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

// attachedFileRoom is what one session's files hold while files arrive into it, counting what each has written.
type attachedFileRoom struct {
	dir     string
	held    int64
	writing map[string]int64
}

// attachedFileRooms is keyed by session folder, not kept on an agent: /clear moves an agent to a new session
// mid-upload, and a session adopted again after eviction gets a second agent. Its lock also numbers the files.
var attachedFileRooms = struct {
	sync.Mutex
	rooms map[string]*attachedFileRoom
}{rooms: map[string]*attachedFileRoom{}}

// attachedFileUpload is a file arriving under its partial name.
type attachedFileUpload struct {
	room    *attachedFileRoom
	f       *os.File
	partial string
	saved   string
}

// Write counts p against the session's quota before writing it, so files arriving at once share the room.
func (up *attachedFileUpload) Write(p []byte) (int, error) {
	attachedFileRooms.Lock()
	if up.room.held+int64(len(p)) > maxSessionFileBytes {
		attachedFileRooms.Unlock()
		return 0, errFileQuota
	}
	up.room.held += int64(len(p))
	up.room.writing[up.partial] += int64(len(p))
	attachedFileRooms.Unlock()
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
	return saveFileIn(a.pasteSession(), name, body)
}

// saveFileIn is SaveFileAttachment for an upload to session, which /clear can have left since.
func saveFileIn(session, name string, body io.Reader) (serverapi.FileUploadResponse, error) {
	up, err := reserveAttachedFile(session, attachedFileName(name))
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
		// A chunked body can hand over its last bytes with the timeout, and a write refusing them is the answer.
		if timeout, ok := errors.AsType[net.Error](read.err); ok && timeout.Timeout() && errors.Is(err, read.err) {
			err = errFileTimeout
		}
	case n == 0:
		err = errFileEmpty
	case n > serverapi.MaxFileBytes:
		err = errFileTooLarge
	}
	if err := up.finish(err); err != nil {
		return serverapi.FileUploadResponse{}, err
	}
	return serverapi.FileUploadResponse{Path: up.saved, Bytes: n}, nil
}

// reserveAttachedFile creates the session's next file under its partial name and measures what the session's files hold.
func reserveAttachedFile(session, name string) (*attachedFileUpload, error) {
	dir, err := appdirs.CachePath("code-files", session)
	if err != nil {
		return nil, err
	}
	attachedFileRooms.Lock()
	defer attachedFileRooms.Unlock()
	room := attachedFileRooms.rooms[dir]
	if room == nil {
		room = &attachedFileRoom{dir: dir, writing: map[string]int64{}}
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
		_, arriving := room.writing[file]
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
	for _, written := range room.writing {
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
	up := &attachedFileUpload{room: room, partial: filepath.Join(dir, "."+base+".part"), saved: saved}
	if up.f, err = os.OpenFile(up.partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
		return nil, err
	}
	room.held = held
	room.writing[up.partial] = 0
	attachedFileRooms.rooms[dir] = room
	return up, nil
}

// finish gives a whole file the name its message will use, or removes what arrived of one refused.
func (up *attachedFileUpload) finish(err error) error {
	attachedFileRooms.Lock()
	defer attachedFileRooms.Unlock()
	if err == nil {
		err = os.Rename(up.partial, up.saved)
	}
	if err != nil {
		_ = os.Remove(up.partial)
		up.room.held -= up.room.writing[up.partial]
	}
	delete(up.room.writing, up.partial)
	if len(up.room.writing) == 0 {
		delete(attachedFileRooms.rooms, up.room.dir)
	}
	return err
}
