// Package appdirs resolves piko's per-user files under the host application's XDG directories.
package appdirs

import (
	"context"
	"sync"

	"github.com/parallelworks/foundation/xdg"
)

// App is the default for piko embedded in pw.
const App = "pw"

var (
	embedded   = xdg.New(App)
	standalone = xdg.New("piko")
	selectOnce sync.Once
	selected   *xdg.Dirs
)

// UseStandalone must run at standalone process startup, before resolving any paths.
func UseStandalone() {
	selectOnce.Do(func() { selected = standalone })
	if selected != standalone {
		panic("appdirs: standalone mode selected after using pw's directories") //nolint:forbidigo // Mixing stores in one process would split daemon locks from their sockets.
	}
}

func dirs() *xdg.Dirs {
	selectOnce.Do(func() { selected = embedded })
	return selected
}

func Standalone() bool { return dirs() == standalone }

// The sandbox must protect the other application's files without creating them.
func other() *xdg.Dirs {
	if Standalone() {
		return embedded
	}
	return standalone
}

func OtherStatePath() (string, error)  { return other().StatePath() }
func OtherConfigPath() (string, error) { return other().ConfigPath() }
func OtherCachePath() (string, error)  { return other().CachePath() }

func StateDir() (string, error)                          { return dirs().StateDir() }
func ConfigFile(parts ...string) (string, error)         { return dirs().ConfigFile(parts...) }
func CacheFile(parts ...string) (string, error)          { return dirs().CacheFile(parts...) }
func StateFile(parts ...string) (string, error)          { return dirs().StateFile(parts...) }
func ConfigPath(parts ...string) (string, error)         { return dirs().ConfigPath(parts...) }
func CachePath(parts ...string) (string, error)          { return dirs().CachePath(parts...) }
func StatePath(parts ...string) (string, error)          { return dirs().StatePath(parts...) }
func EnsureParent(path string) error                     { return dirs().EnsureParent(path) }
func EnsureDir(dir string) error                         { return dirs().EnsureDir(dir) }
func EnsureDirOnce(dir string) error                     { return dirs().EnsureDirOnce(dir) }
func MkdirStateTemp(name, prefix string) (string, error) { return dirs().MkdirStateTemp(name, prefix) }
func AcquireFileLock(path string) (func(), error)        { return dirs().AcquireFileLock(path) }
func ProbeFileLock(path string) (bool, error)            { return dirs().ProbeFileLock(path) }
func AcquireFileLockContext(ctx context.Context, path string) (func(), error) {
	return dirs().AcquireFileLockContext(ctx, path)
}
