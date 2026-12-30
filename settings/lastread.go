package settings

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// StaleError is why a settings file that is there couldn't be read. It comes with what this process last read from the file. A caller that applies settings uses that, as going on without the file would drop its deny rules. One that writes the file must not.
type StaleError struct{ Err error }

func (e *StaleError) Error() string { return e.Err.Error() }

func (e *StaleError) Unwrap() error { return e.Err }

// lastRead is each settings file's content as this process last read or wrote it.
var lastRead sync.Map

func rememberRead(path string, data []byte) { lastRead.Store(filepath.Clean(path), data) }

// readKeepingLast is read, which reads the file at path, with a StaleError and the last content when the file can't be read. A file that is gone, or that read refuses for what it is, has no last content.
func readKeepingLast(path string, read func() ([]byte, error)) ([]byte, error) {
	data, err := read()
	if err == nil {
		rememberRead(path, data)
		return data, nil
	}
	if _, unread := errors.AsType[*fs.PathError](err); !unread || isMissing(err) {
		lastRead.Delete(filepath.Clean(path))
		return nil, err
	}
	if last, ok := lastRead.Load(filepath.Clean(path)); ok {
		return last.([]byte), &StaleError{err}
	}
	return nil, err
}

// ReadUserFile reads a settings file of the user's own, with a StaleError as readKeepingLast does.
func ReadUserFile(path string) ([]byte, error) {
	return readKeepingLast(path, func() ([]byte, error) { return os.ReadFile(path) })
}

// isMissing tells a file that isn't there, or whose folder is a file, from one that can't be read.
func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
