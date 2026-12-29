package regularfile

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/term"
)

// ErrNotRegular is why Open refuses a pipe or a terminal.
var ErrNotRegular = errors.New("not a regular file")

// Open is os.Open but for a pipe or a terminal, whose read waits until something writes to it. A folder or a device such as /dev/null opens as ever.
func Open(path string) (*os.File, error) {
	return OpenWith(path, func(flag int) (*os.File, error) { return os.OpenFile(path, flag, 0) })
}

// OpenWith is Open for a caller that opens path its own way, with the flags open is given.
func OpenWith(path string, open func(flag int) (*os.File, error)) (*os.File, error) {
	refused := &fs.PathError{Op: "open", Path: path, Err: ErrNotRegular}
	// Left unopened, as a program waiting to write to a pipe would take the open for its reader.
	if info, err := os.Stat(path); err == nil && info.Mode()&fs.ModeNamedPipe != 0 {
		return nil, refused
	}
	// O_NONBLOCK so that a pipe put there since doesn't hold the open.
	f, err := open(os.O_RDONLY | syscall.O_NONBLOCK)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && (info.Mode()&fs.ModeNamedPipe != 0 || info.Mode()&fs.ModeCharDevice != 0 && term.IsTerminal(int(f.Fd()))) {
		err = refused
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// ReadFile is os.ReadFile for what Open opens.
func ReadFile(path string) ([]byte, error) {
	f, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var data bytes.Buffer
	if info, err := f.Stat(); err == nil && info.Mode().IsRegular() {
		data.Grow(int(info.Size()) + bytes.MinRead)
	}
	_, err = data.ReadFrom(f)
	return data.Bytes(), err
}

// ReadCapped reads up to limit bytes of a regular file, following symlinks.
func ReadCapped(path string, limit int64) ([]byte, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit))
	return data, err == nil
}
