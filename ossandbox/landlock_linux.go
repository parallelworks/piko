//go:build linux

package ossandbox

import (
	"errors"
	"fmt"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/unix"
)

func landlockABI() (int, error) {
	version, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0, fmt.Errorf("query Landlock ABI: %w", errno)
	}
	abi := int(version)
	_, err := landlockWriteAccess(abi)
	return abi, err
}

// Only filesystem operations mediated by these rights are confined, not metadata changes such as chmod.
func landlockWriteAccess(abi int) (uint64, error) {
	if abi < 3 {
		return 0, fmt.Errorf("%w: Landlock ABI %d cannot restrict truncation; need ABI 3 or later", ErrUnavailable, abi)
	}
	mask := uint64(unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE |
		unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE | unix.LANDLOCK_ACCESS_FS_REFER |
		unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SYM |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK)
	if abi >= 5 {
		mask |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	return mask, nil
}

// Call on a locked OS thread in a disposable helper; exec on that thread on success, exit on error.
func applyLandlock(abi int, writable []string) error {
	mask, err := landlockWriteAccess(abi)
	if err != nil {
		return err
	}
	// Pass just handled_access_fs, the first u64 of landlock_ruleset_attr on every ABI.
	ruleset, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&mask)), unsafe.Sizeof(mask), 0)
	if errno != 0 {
		return fmt.Errorf("create Landlock filesystem ruleset: %w", errno)
	}
	defer unix.Close(int(ruleset))
	if err := allowDevNull(ruleset); err != nil {
		return fmt.Errorf("allow shell redirection to /dev/null: %w", err)
	}
	for _, root := range writable {
		// Nothing can be made at a missing root without a rule on a folder above it, so leaving it out grants nothing; bubblewrap leaves it out too.
		if err := addLandlockRoot(ruleset, root, mask); err != nil && !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("add Landlock writable directory %q: %w", root, err)
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("set no_new_privs for Landlock: %w", err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, ruleset, 0, 0); errno != 0 {
		return fmt.Errorf("enforce Landlock filesystem ruleset: %w", errno)
	}
	return nil
}

func allowDevNull(ruleset uintptr) error {
	fd, err := unix.Open("/dev/null", unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFCHR || st.Rdev != unix.Mkdev(1, 3) {
		return errors.New("not the null device")
	}
	return allowLandlockFD(ruleset, fd, unix.LANDLOCK_ACCESS_FS_WRITE_FILE|unix.LANDLOCK_ACCESS_FS_TRUNCATE)
}

func addLandlockRoot(ruleset uintptr, root string, mask uint64) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return errors.New("not a canonical absolute path")
	}
	// Open and pin the directory in one lookup; never follow a replacement symlink, even in a parent.
	fd, err := unix.Openat2(unix.AT_FDCWD, root, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return allowLandlockFD(ruleset, fd, mask)
}

func allowLandlockFD(ruleset uintptr, fd int, mask uint64) error {
	rule := unix.LandlockPathBeneathAttr{Allowed_access: mask, Parent_fd: int32(fd)}
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, ruleset, unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}
