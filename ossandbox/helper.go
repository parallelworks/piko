package ossandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/parallelworks/piko/internal/gocache"
)

// self is the file this process runs from, as DispatchHelper found it.
var self struct {
	path string
	info os.FileInfo
}

// DispatchHelper returns only for normal CLI invocations. A program calls it before anything else.
func DispatchHelper() {
	if len(os.Args) > 2 && os.Args[1] == "__sandbox" && os.Args[2] == "go-cache" {
		if err := gocache.Main(os.Args[3:]); err != nil {
			fmt.Fprintln(os.Stderr, "pw: go build cache:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	dispatchLaunch()
	if path, err := os.Executable(); err == nil {
		if path, err = filepath.EvalSymlinks(path); err == nil {
			self.path = path
			self.info, _ = os.Stat(path)
		}
	}
}

// GoCacheProgram is the GOCACHEPROG with which a go command under p writes the build cache dir and only reads from, or "" where this process's program can't serve it, as once an update replaced it: a go command fails with a GOCACHEPROG that doesn't start.
func (p Policy) GoCacheProgram(dir, from string) string {
	if self.info == nil || p.StateDir != "" && within(self.path, p.StateDir) || p.OtherStateDir != "" && within(self.path, p.OtherStateDir) {
		return ""
	}
	info, err := os.Stat(self.path)
	if err != nil || !os.SameFile(info, self.info) || info.Size() != self.info.Size() || !info.ModTime().Equal(self.info.ModTime()) {
		return ""
	}
	args := []string{self.path, "__sandbox", "go-cache", dir, from}
	for i, arg := range args {
		// The go command splits on spaces outside quotes, and has no escapes.
		switch {
		case !strings.ContainsAny(arg, " \t\r\n'\""):
		case !strings.Contains(arg, "'"):
			args[i] = "'" + arg + "'"
		case !strings.Contains(arg, `"`):
			args[i] = `"` + arg + `"`
		default:
			return ""
		}
	}
	return strings.Join(args, " ")
}
