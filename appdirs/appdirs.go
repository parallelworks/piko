// Package appdirs resolves where piko keeps its per-user files, through
// foundation's xdg: config in ~/.config/pw, cache in ~/.cache/pw and state in
// ~/.local/state/pw, honoring the XDG_*_HOME overrides.
package appdirs

import (
	"context"

	"github.com/parallelworks/foundation/xdg"
)

// App is pw's: piko shares pw's folders.
const App = "pw"

// dirs remembers what EnsureDirOnce walked, so piko keeps just this one.
var dirs = xdg.New(App)

func StateDir() (string, error)                          { return dirs.StateDir() }
func ConfigFile(parts ...string) (string, error)         { return dirs.ConfigFile(parts...) }
func CacheFile(parts ...string) (string, error)          { return dirs.CacheFile(parts...) }
func StateFile(parts ...string) (string, error)          { return dirs.StateFile(parts...) }
func ConfigPath(parts ...string) (string, error)         { return dirs.ConfigPath(parts...) }
func CachePath(parts ...string) (string, error)          { return dirs.CachePath(parts...) }
func StatePath(parts ...string) (string, error)          { return dirs.StatePath(parts...) }
func EnsureParent(path string) error                     { return dirs.EnsureParent(path) }
func EnsureDir(dir string) error                         { return dirs.EnsureDir(dir) }
func EnsureDirOnce(dir string) error                     { return dirs.EnsureDirOnce(dir) }
func MkdirStateTemp(name, prefix string) (string, error) { return dirs.MkdirStateTemp(name, prefix) }
func AcquireFileLock(path string) (func(), error)        { return dirs.AcquireFileLock(path) }
func ProbeFileLock(path string) (bool, error)            { return dirs.ProbeFileLock(path) }
func AcquireFileLockContext(ctx context.Context, path string) (func(), error) {
	return dirs.AcquireFileLockContext(ctx, path)
}
