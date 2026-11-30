//go:build linux

package ossandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// bwrapHost is how bubblewrap runs on this machine.
type bwrapHost struct {
	path string
	// network is whether bubblewrap can give a command its own network, cut off from the host's.
	network bool
}

var bwrapProbe struct {
	once sync.Once
	host bwrapHost
	err  error
}

// bubblewrap finds how bubblewrap runs here, once.
func bubblewrap(ctx context.Context) (bwrapHost, error) {
	bwrapProbe.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		bwrapProbe.host, bwrapProbe.err = probeBwrap(ctx)
	})
	return bwrapProbe.host, bwrapProbe.err
}

func probeBwrap(ctx context.Context) (bwrapHost, error) {
	path, err := findBwrap()
	if err != nil {
		return bwrapHost{}, err
	}
	try := func(extra ...string) error {
		args := append([]string{"--new-session", "--die-with-parent", "--unshare-user", "--unshare-pid", "--unshare-ipc", "--ro-bind", "/", "/", "--dev", "/dev"}, extra...)
		out, err := exec.CommandContext(ctx, path, append(args, "--", "true")...).CombinedOutput()
		if err != nil {
			return errors.New(cmp.Or(strings.TrimSpace(string(out)), err.Error()))
		}
		return nil
	}
	// No fallback to the host's /proc, as in a container: a fresh one shows the command only its own processes.
	if err := try("--proc", "/proc"); err != nil {
		return bwrapHost{}, fmt.Errorf("bubblewrap can't create a sandbox here: %w", err)
	}
	return bwrapHost{path: path, network: try("--proc", "/proc", "--unshare-net") == nil}, nil
}

// findBwrap prefers the system's bubblewrap to one found on PATH. The path is resolved through symlinks, as Policy's are, so Wrap's check sees where it really lies.
func findBwrap() (string, error) {
	for _, path := range []string{"/usr/bin/bwrap", "/bin/bwrap", "/usr/local/bin/bwrap"} {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return filepath.EvalSymlinks(path)
		}
	}
	if path, err := exec.LookPath("bwrap"); err == nil {
		if path, err = filepath.Abs(path); err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(path)
	}
	return "", errors.New("bubblewrap (bwrap) isn't installed")
}

var errNoNetworkNamespace = errors.New("bubblewrap can't cut a command off from the network here, as where network namespaces are turned off")

// Available reports how this machine confines a command, or why it can't. pw never opens a sandboxed command's network, so a host that can't close it has no sandbox.
func Available(ctx context.Context) (Method, error) {
	host, err := bubblewrap(ctx)
	if err != nil {
		return "", err
	}
	if !host.network {
		return "", errNoNetworkNamespace
	}
	return MethodBwrap, nil
}

// Wrap is the command running shell -c command in dir under p. The caller starts it with its Files and closes them.
func Wrap(ctx context.Context, p Policy, shell, command, dir string) (Command, error) {
	host, err := bubblewrap(ctx)
	if err != nil {
		return Command{}, err
	}
	if !p.Network && !host.network {
		return Command{}, errNoNetworkNamespace
	}
	if len(p.Sockets) > 0 {
		return Command{}, errors.New("bubblewrap can't open one Unix socket and not the rest")
	}
	// A bubblewrap the command could have replaced would run whatever it wrote.
	for _, root := range p.Writable {
		if within(host.path, root) {
			return Command{}, fmt.Errorf("bubblewrap at %s lies in a folder sandboxed commands can write", host.path)
		}
	}
	filter, err := unixSocketFilter(runtime.GOARCH)
	if err != nil {
		return Command{}, err
	}
	// The filter is the command's first extra file, descriptor 3.
	args, err := bwrapArgs(p, shell, command, dir, 3, os.Stat)
	if err != nil {
		return Command{}, err
	}
	seccomp, err := readOnlyPipe(filter)
	if err != nil {
		return Command{}, err
	}
	return Command{Argv: append([]string{host.path}, args...), Files: []*os.File{seccomp}, Method: MethodBwrap}, nil
}

// readOnlyPipe is the read end of a pipe holding data, its write end closed, so a reader sees it whole and then its end.
func readOnlyPipe(data []byte) (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	// The filter is far smaller than a pipe's buffer, so this never blocks.
	_, err = w.Write(data)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = r.Close()
		return nil, err
	}
	return r, nil
}
