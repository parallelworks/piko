//go:build linux

package ossandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var bwrapProbe struct {
	sync.Mutex
	done bool
	path string
	err  error
}

func bubblewrap(ctx context.Context) (string, error) {
	bwrapProbe.Lock()
	defer bwrapProbe.Unlock()
	if !bwrapProbe.done {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		bwrapProbe.path, bwrapProbe.err = probeBwrap(ctx)
		// A probe a loaded host kept from finishing says nothing about bubblewrap, so the next command asks again.
		bwrapProbe.done = !errors.Is(bwrapProbe.err, context.DeadlineExceeded)
	}
	return bwrapProbe.path, bwrapProbe.err
}

func probeBwrap(ctx context.Context) (string, error) {
	path, err := systemProgram("bwrap", "/usr/bin", "/bin", "/usr/local/bin")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: bubblewrap isn't installed in a system directory", ErrUnavailable)
		}
		return "", err
	}
	truth, err := systemProgram("true", "/usr/bin", "/bin")
	if err != nil {
		return "", fmt.Errorf("find trusted probe command: %w", err)
	}
	filter, err := unixSocketFilter(runtime.GOARCH)
	if err != nil {
		return "", err
	}
	if err := bwrapUsable(ctx, func(ownNetwork bool) (string, error) { return tryBwrap(ctx, path, truth, filter, ownNetwork) }); err != nil {
		return "", err
	}
	return path, nil
}

// tryBwrap runs a trusted no-op under bubblewrap as pw sandboxes a command, with a network of its own when ownNetwork.
func tryBwrap(ctx context.Context, path, truth string, filter []byte, ownNetwork bool) (string, error) {
	// bubblewrap reads the filter to its end, so each run gets its own.
	f, err := sealedFile(filter)
	if err != nil {
		return "", err
	}
	defer f.Close()
	args := []string{"--new-session", "--die-with-parent", "--unshare-user", "--unshare-pid", "--unshare-ipc"}
	if ownNetwork {
		args = append(args, "--unshare-net")
	}
	args = append(args, "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--seccomp", "3", "--", truth)
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env, cmd.Dir, cmd.ExtraFiles = launcherEnv(), "/", []*os.File{f}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// bwrapUsable is nil where bubblewrap sandboxes a command with a network of its own, and wraps ErrUnavailable where the host's namespace policy keeps it from doing so.
func bwrapUsable(ctx context.Context, try func(ownNetwork bool) (string, error)) error {
	msg, err := try(true)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exit.ExitCode() != 1 {
		return fmt.Errorf("probe bubblewrap: %w: %s", err, msg)
	}
	if bwrapNamespaceUnavailable(msg) {
		return fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	// pw never opens a sandboxed command's network, so bubblewrap that works only without a network of its own, as where a namespace limit leaves none, can't serve.
	if _, again := try(false); again == nil {
		return fmt.Errorf("%w: bubblewrap can't give a command a network of its own here: %s", ErrUnavailable, msg)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if bwrapHostRefuses(msg) {
		return fmt.Errorf("%w: %s", ErrUnavailable, msg)
	}
	return fmt.Errorf("probe bubblewrap: %w: %s", err, msg)
}

// bwrapHostRefuses is where the host refuses what every run needs: any user namespace, as where user.max_user_namespaces is 0 or SELinux denies one, or a /proc of its own, as in a container that masks parts of its /proc.
func bwrapHostRefuses(msg string) bool {
	return slices.Contains([]string{
		"bwrap: Creating new namespace failed: nesting depth or /proc/sys/user/max_*_namespaces exceeded (ENOSPC)",
		"bwrap: Creating new namespace failed: No space left on device",
		"bwrap: Creating new namespace failed: Permission denied",
		"bwrap: Creating new namespace failed: Too many users",
		"bwrap: Can't mount proc on /newroot/proc: Operation not permitted",
		"bwrap: Can't mount proc on /proc: Operation not permitted",
	}, msg)
}

func bwrapNamespaceUnavailable(msg string) bool {
	// Released bubblewrap says "No permissions to creating new namespace".
	return strings.HasPrefix(msg, "bwrap: No permissions to create a new namespace,") || strings.HasPrefix(msg, "bwrap: No permissions to creating new namespace,") ||
		strings.HasPrefix(msg, "bwrap: Creating new namespace failed, likely because the kernel does not support user namespaces") ||
		msg == "bwrap: Creating new namespace failed: Operation not permitted" ||
		msg == "bwrap: setting up uid map: Permission denied" || msg == "bwrap: setting up uid map: Operation not permitted"
}

// Neither PATH nor a writable link anywhere in the search can choose code that runs before confinement.
func systemProgram(name string, dirs ...string) (string, error) {
	for _, dir := range dirs {
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return "", err
		}
		resolved, err := trustedPath(path, 40)
		if errors.Is(err, ErrUnavailable) {
			return "", fmt.Errorf("installed %s: %w", name, err)
		}
		if err != nil {
			// A broken installed link is not an absent candidate.
			return "", fmt.Errorf("invalid installed %s: %s", name, err.Error())
		}
		return resolved, nil
	}
	return "", os.ErrNotExist
}

// A user namespace shows a file whose owner it doesn't map, such as real root's in an unprivileged Apptainer container, as the overflow user's.
var (
	overflowUID     = func() uint32 { return procUint("/proc/sys/kernel/overflowuid", 65534) }
	inUserNamespace = func() bool {
		data, err := os.ReadFile("/proc/self/uid_map")
		return err == nil && strings.Join(strings.Fields(string(data)), " ") != "0 0 4294967295"
	}
)

func procUint(path string, fallback uint32) uint32 {
	data, err := os.ReadFile(path)
	if err != nil {
		return fallback
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32)
	if err != nil {
		return fallback
	}
	return uint32(n)
}

// ownerCheck refuses a path root doesn't control, but for one whose owner this user namespace can't show: there pw can't tell, so bubblewrap counts as unavailable.
func ownerCheck(at string, info os.FileInfo) error {
	uid := info.Sys().(*syscall.Stat_t).Uid
	writable := info.Mode()&os.ModeSymlink == 0 && info.Mode().Perm()&0o022 != 0
	switch {
	case uid == 0 && !writable:
		return nil
	case uid == overflowUID() && !writable && inUserNamespace():
		return fmt.Errorf("%w: this user namespace doesn't show who owns %s, so pw can't confirm root controls it", ErrUnavailable, at)
	default:
		return fmt.Errorf("%s isn't a root-controlled system path", at)
	}
}

func trustedPath(path string, links int) (string, error) {
	at := "/"
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		at = filepath.Join(at, part)
		info, err := os.Lstat(at)
		if err != nil {
			return "", err
		}
		if err := ownerCheck(at, info); err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if links == 0 {
				return "", errors.New("too many symbolic links")
			}
			target, err := os.Readlink(at)
			if err != nil {
				return "", err
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(at), target)
			}
			return trustedPath(filepath.Join(append([]string{target}, parts[i+1:]...)...), links-1)
		}
		if i == len(parts)-1 && (!info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0) {
			return "", fmt.Errorf("%s is not a regular executable", at)
		}
	}
	return at, nil
}

func hostCapability(err error) error {
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return err
}

func selectLinux(ctx context.Context, bwrap, seccomp, landlock func() error) (Method, error) {
	probe := func(f func() error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := f()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	bw := probe(bwrap)
	if bw == nil {
		return MethodBwrap, nil
	}
	if !errors.Is(bw, ErrUnavailable) {
		return "", bw
	}
	// Both partial backends need the same socket filter.
	if err := probe(seccomp); err != nil {
		if errors.Is(err, ErrUnavailable) {
			return "", fmt.Errorf("%w; %w", bw, err)
		}
		return "", err
	}
	if err := probe(landlock); err != nil {
		if errors.Is(err, ErrUnavailable) {
			return MethodSeccomp, nil
		}
		return "", err
	}
	return MethodLandlock, nil
}

func Available(ctx context.Context) (Method, error) {
	return selectLinux(ctx, func() error { _, err := bubblewrap(ctx); return err },
		func() error { return hostCapability(probeNetworkSeccomp()) },
		func() error { _, err := landlockABI(); return hostCapability(err) })
}

// WrapMethod constructs only the pinned method. Kernel enforcement errors abort the child before exec.
func WrapMethod(ctx context.Context, m Method, p Policy, shell, command, dir string) (Command, error) {
	if err := ctx.Err(); err != nil {
		return Command{}, err
	}
	if !filepath.IsAbs(dir) || shell == "" {
		return Command{}, errors.New("a sandbox requires an absolute working directory and a shell")
	}
	if len(p.Sockets) > 0 {
		return Command{}, fmt.Errorf("%s can't open one Unix socket and not the rest", m)
	}
	launch := launchRecord{Method: m, Shell: shell, Command: command, Dir: dir}
	path := "/proc/self/exe"
	argv := []string{"__sandbox", "exec"}
	var files []*os.File
	switch m {
	case MethodLandlock, MethodSeccomp:
		if p.Network {
			return Command{}, fmt.Errorf("%s cannot allow IP networking", m)
		}
		if m == MethodLandlock {
			launch.Writable = slices.Clone(p.Writable)
			// bubblewrap's private /dev has a writable shm; POSIX semaphores and shared memory, as Python's multiprocessing uses, need one.
			if shm, err := filepath.EvalSymlinks("/dev/shm"); err == nil && !slices.Contains(launch.Writable, shm) {
				launch.Writable = append(launch.Writable, shm)
			}
		}
	case MethodBwrap:
		var err error
		path, err = bubblewrap(ctx)
		if err != nil {
			// A pinned launch failure must never count as method unavailability.
			return Command{}, fmt.Errorf("cannot launch selected bubblewrap: %s", err.Error())
		}
		if slices.ContainsFunc(p.Writable, func(root string) bool { return within(path, root) }) {
			return Command{}, fmt.Errorf("bubblewrap at %s lies in a folder sandboxed commands can write", path)
		}
		// Descriptor 3 holds the sealed launch record; 4 the socket filter; 5 this running pw, not its replaceable name on disk.
		argv, err = bwrapArgs(p, "/", 4, os.Stat, "/proc/self/fd/5", "__sandbox", "exec")
		if err != nil {
			return Command{}, err
		}
		filter, err := unixSocketFilter(runtime.GOARCH)
		if err != nil {
			return Command{}, err
		}
		f, err := sealedFile(filter)
		if err != nil {
			return Command{}, err
		}
		exe, err := os.Open("/proc/self/exe")
		if err != nil {
			_ = f.Close()
			return Command{}, err
		}
		files = []*os.File{f, exe}
	default:
		return Command{}, fmt.Errorf("cannot run sandbox method %q on Linux", m)
	}
	// A caller forgetting Prepare must not start a loader or the Go runtime with the target environment.
	return Command{Argv: append([]string{"/dev/null/unprepared-sandbox"}, argv...), Method: m, Files: files, prepare: launch.prepare(path)}, nil
}
