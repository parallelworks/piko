package regularfile

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"
	"time"

	"golang.org/x/term"
)

// ErrNotRegular is why Open refuses a pipe or a terminal, and ReadFile a device too.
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
	f, err := OpenUnchecked(open)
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

// Linux has a program give up its lease on a file within 45 seconds of another opening it, unless /proc/sys/fs/lease-break-time says otherwise.
const (
	leaseWait = time.Minute
	leasePoll = 10 * time.Millisecond
)

// OpenUnchecked opens with open, given flags that keep a pipe from holding it and a terminal from becoming the session's own, for a caller that checks what it opened. It is a plain open otherwise: it waits while another program gives up its lease on the file, and leaves reads free to wait as they would.
func OpenUnchecked(open func(flag int) (*os.File, error)) (*os.File, error) {
	// Without O_NOCTTY, a terminal becomes the session's own when the process leads one, as the daemon does, which then ends when the terminal closes.
	const flag = os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOCTTY
	f, err := open(flag)
	// O_NONBLOCK fails the open of a leased file at once. It is tried again with the flag, as a pipe may be put there meanwhile.
	for end := time.Now().Add(leaseWait); errors.Is(err, syscall.EAGAIN) && time.Now().Before(end); {
		time.Sleep(leasePoll)
		f, err = open(flag)
	}
	if err != nil {
		return nil, err
	}
	if err := setBlocking(f, syscall.SetNonblock); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// setBlocking clears the O_NONBLOCK f was opened with, which f.Fd leaves set and a network filesystem can fail a read over. setNonblock is syscall.SetNonblock, which takes an int, but a Handle on Windows.
func setBlocking[FD ~int | ~uintptr](f *os.File, setNonblock func(fd FD, nonblocking bool) error) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var setErr error
	err = conn.Control(func(fd uintptr) { setErr = setNonblock(FD(fd), false) })
	return cmp.Or(err, setErr)
}

// ReadFile is os.ReadFile for a regular file. A device is refused, as one such as /dev/zero goes on without end. A folder isn't, as the error of reading one says what it is.
func ReadFile(path string) ([]byte, error) {
	f, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return nil, &fs.PathError{Op: "open", Path: path, Err: ErrNotRegular}
	}
	return io.ReadAll(f)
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
