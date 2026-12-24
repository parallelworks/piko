//go:build linux

package ossandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const launchSeals = unix.F_SEAL_WRITE | unix.F_SEAL_SHRINK | unix.F_SEAL_GROW | unix.F_SEAL_SEAL
const maxRecord = 8 << 20

func sealedFile(data []byte) (*os.File, error) {
	fd, err := unix.MemfdCreate("pw-sandbox", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, fmt.Errorf("create private sandbox input: %w", err)
	}
	f := os.NewFile(uintptr(fd), "pw-sandbox")
	if _, err = f.Write(data); err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err == nil {
		_, err = unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS, launchSeals)
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("seal private sandbox input: %w", err)
	}
	return f, nil
}

// Neither the dynamic loader nor pw package initialization should see the workspace, its environment or its config.
func launcherEnv() []string { return []string{"PATH=/usr/bin:/bin", "HOME=/dev/null", "LC_ALL=C"} }

type launchRecord struct {
	Method              Method
	Shell, Command, Dir string
	Writable, Env       []string
}

// launchBytes carries launchRecord's strings as bytes: JSON would coerce invalid UTF-8, such as a Latin-1 variable, rather than keep the authorized bytes.
type launchBytes struct {
	Method              Method
	Shell, Command, Dir []byte
	Writable, Env       [][]byte
}

func (r launchRecord) MarshalJSON() ([]byte, error) {
	return json.Marshal(launchBytes{Method: r.Method, Shell: []byte(r.Shell), Command: []byte(r.Command), Dir: []byte(r.Dir), Writable: toBytes(r.Writable), Env: toBytes(r.Env)})
}

func (r *launchRecord) UnmarshalJSON(data []byte) error {
	var b launchBytes
	if err := json.Unmarshal(data, &b); err != nil {
		return err
	}
	*r = launchRecord{Method: b.Method, Shell: string(b.Shell), Command: string(b.Command), Dir: string(b.Dir), Writable: fromBytes(b.Writable), Env: fromBytes(b.Env)}
	return nil
}

func toBytes(s []string) [][]byte {
	out := make([][]byte, len(s))
	for i, v := range s {
		out[i] = []byte(v)
	}
	return out
}

func fromBytes(b [][]byte) []string {
	out := make([]string, len(b))
	for i, v := range b {
		out[i] = string(v)
	}
	return out
}

func (r launchRecord) prepare(path string) func(*Command, *exec.Cmd) error {
	return func(c *Command, cmd *exec.Cmd) error {
		if cmd.Path != c.Argv[0] || !slices.Equal(cmd.Args, c.Argv) || !slices.Equal(cmd.ExtraFiles, c.Files) {
			return errors.New("modified sandbox launch arguments or inherited descriptors")
		}
		for _, stream := range []any{cmd.Stdin, cmd.Stdout, cmd.Stderr} {
			if f, ok := stream.(*os.File); ok && f != nil {
				if err := checkStdio(int(f.Fd())); err != nil {
					return err
				}
			}
		}
		r.Env = cmd.Environ()
		for _, s := range slices.Concat([]string{r.Shell, r.Command, r.Dir}, r.Writable, r.Env) {
			if strings.IndexByte(s, 0) >= 0 {
				return errors.New("invalid string in sandbox launch input")
			}
		}
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if len(data) > maxRecord {
			return errors.New("sandbox launch input too large")
		}
		f, err := sealedFile(data)
		if err != nil {
			return err
		}
		c.Files = append([]*os.File{f}, c.Files...)
		cmd.ExtraFiles = c.Files
		cmd.Env, cmd.Dir = launcherEnv(), "/"
		cmd.Path, cmd.Args = path, append([]string{path}, c.Argv[1:]...)
		return nil
	}
}

// dispatchLaunch returns unless this process is to launch a sandboxed command; the disposable helper execs or exits on its locked thread.
func dispatchLaunch() {
	if !slices.Equal(os.Args[1:], []string{"__sandbox", "exec"}) {
		return
	}
	runtime.LockOSThread()
	if err := runHelper(); err != nil {
		fmt.Fprintln(os.Stderr, "pw: sandbox refused launch:", err)
	}
	os.Exit(125)
}

func runHelper() error {
	for fd := range 3 {
		if err := checkStdio(fd); err != nil {
			return err
		}
	}
	input := os.NewFile(3, "sandbox launch input")
	seals, err := unix.FcntlInt(3, unix.F_GET_SEALS, 0)
	if err != nil || seals&launchSeals != launchSeals {
		return errors.New("missing sealed sandbox launch input")
	}
	info, err := input.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxRecord {
		return errors.New("invalid sandbox launch input")
	}
	var r launchRecord
	if err := json.NewDecoder(io.NewSectionReader(input, 0, info.Size())).Decode(&r); err != nil {
		return fmt.Errorf("read sandbox launch input: %w", err)
	}
	if err := input.Close(); err != nil {
		return err
	}
	if err := closeOnExecFrom3(); err != nil {
		return fmt.Errorf("isolate sandbox descriptors: %w", err)
	}
	switch r.Method {
	case MethodLandlock:
		abi, err := landlockABI()
		if err != nil {
			return err
		}
		if err := applyLandlock(abi, r.Writable); err != nil {
			return err
		}
		fallthrough
	case MethodSeccomp:
		if err := applyNetworkSeccomp(); err != nil {
			return err
		}
	case MethodBwrap:
		// bubblewrap has already applied the mount policy, namespaces and filter before executing this helper by fd.
	default:
		return fmt.Errorf("invalid sandbox method %q", r.Method)
	}
	if err := os.Chdir(r.Dir); err != nil {
		return err
	}
	var path string
	for _, entry := range r.Env {
		if v, ok := strings.CutPrefix(entry, "PATH="); ok {
			path = v
		}
	}
	if err := os.Setenv("PATH", path); err != nil {
		return err
	}
	shell, err := exec.LookPath(r.Shell)
	if err != nil {
		return err
	}
	return unix.Exec(shell, []string{r.Shell, "-c", r.Command}, r.Env)
}

func checkStdio(fd int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFIFO:
		return nil
	case unix.S_IFREG:
		// A file the caller redirected reaches only itself; namespace and pidfd handles stat as regular files too.
		var fs unix.Statfs_t
		if err := unix.Fstatfs(fd, &fs); err != nil {
			return err
		}
		if fs.Type != unix.NSFS_MAGIC && fs.Type != unix.PID_FS_MAGIC && fs.Type != unix.ANON_INODE_FS_MAGIC {
			return nil
		}
	case unix.S_IFCHR:
		if st.Rdev == unix.Mkdev(1, 3) { // /dev/null
			return nil
		}
		if _, err := unix.IoctlGetTermios(fd, unix.TCGETS); err == nil {
			return nil
		}
	}
	return fmt.Errorf("standard descriptor %d must be a pipe, terminal, file or /dev/null", fd)
}

// Go's ExtraFiles doesn't close descriptors inherited without CLOEXEC by pw itself. Older cluster kernels lack close_range.
func closeOnExecFrom3() error {
	err := unix.CloseRange(3, math.MaxUint32, unix.CLOSE_RANGE_CLOEXEC)
	if !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EINVAL) {
		return err
	}
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return err
	}
	for _, f := range fds {
		fd, err := strconv.Atoi(f.Name())
		if err != nil {
			return err
		}
		if fd >= 3 {
			if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC); err != nil && !errors.Is(err, unix.EBADF) {
				return err
			}
		}
	}
	return nil
}
