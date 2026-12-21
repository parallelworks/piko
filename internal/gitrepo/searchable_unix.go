//go:build unix

package gitrepo

import "golang.org/x/sys/unix"

// searchable reports a path git can search, as its access(path, X_OK) does: a folder it may enter, or an executable file.
func searchable(path string) bool {
	return unix.Access(path, unix.X_OK) == nil
}
