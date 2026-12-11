// Package podinit runs piko in a container: it puts pw where the container can run it, and stands in for init.
package podinit

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/core/internal/fsutil"
	"github.com/parallelworks/core/internal/pikolink"
)

// Options are what Run takes from its caller; the zero value runs the daemon on this process's output with no
// signals to pass on.
type Options struct {
	// Signals are passed to the daemon as they arrive.
	Signals <-chan os.Signal
	// Stdout and Stderr are the daemon's, os.Stdout and os.Stderr when nil.
	Stdout, Stderr *os.File
	// OnReap is told each process Run reaps, the daemon included.
	OnReap func(pid int)
	// Env is the daemon's environment, this process's when nil.
	Env []string
}

// PathFirst is environ with dir first on its PATH, so what Install copied there wins over the image's own.
func PathFirst(environ []string, dir string) []string {
	out := make([]string, 0, len(environ)+1)
	path := []string{dir}
	for _, kv := range environ {
		if rest, ok := strings.CutPrefix(kv, "PATH="); ok {
			if rest != "" {
				path = append(path, rest)
			}
			continue
		}
		out = append(out, kv)
	}
	return append(out, "PATH="+strings.Join(path, string(os.PathListSeparator)))
}

func (o Options) stdout() *os.File {
	if o.Stdout != nil {
		return o.Stdout
	}
	return os.Stdout
}

func (o Options) stderr() *os.File {
	if o.Stderr != nil {
		return o.Stderr
	}
	return os.Stderr
}

// Install copies the running pw to dir/pw, and the gh beside it to dir/gh, so a container whose image has neither can
// run them from a volume they share. Each copy is replaced in one rename, and only its owner can write it. An image
// without gh installs pw alone.
func Install(dir string) error {
	self, err := pikolink.Executable()
	if err != nil {
		return err
	}
	return installWithGH(self, dir)
}

func installWithGH(pw, dir string) error {
	if err := install(pw, dir, "pw"); err != nil {
		return err
	}
	err := install(filepath.Join(filepath.Dir(pw), "gh"), dir, "gh")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func install(src, dir, name string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := fsutil.CreateTemp(dir, "."+name+"-", 0o555)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	_, err = io.Copy(tmp, in)
	err = errors.Join(err, tmp.Sync(), tmp.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}
