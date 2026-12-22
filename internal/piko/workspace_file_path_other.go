//go:build !darwin

package piko

import "os"

// openedPath is path, which resolving its symbolic links already spelled as the filesystem does.
func openedPath(_ *os.File, path string) (string, error) { return path, nil }
