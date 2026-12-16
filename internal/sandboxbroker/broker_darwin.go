package sandboxbroker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"github.com/parallelworks/piko/internal/pathfold"
	"github.com/parallelworks/piko/ossandbox"
	"golang.org/x/sys/unix"
)

// Use the OS-assigned cache, not HOME, TMPDIR, or pw's (potentially writable) cache.
func makeBrokerDir(ctx context.Context, p *ossandbox.Policy) (string, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/getconf", "DARWIN_USER_CACHE_DIR")
	cmd.Env = []string{"LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("can't locate macOS user cache: %w", err)
	}
	cache := filepath.Clean(strings.TrimSuffix(string(out), "\n"))
	if !strings.HasPrefix(cache, "/var/folders/") || filepath.Base(cache) != "C" {
		return "", errors.New("unrecognized macOS user cache path")
	}
	return privateBrokerDir("/private"+cache, p)
}

func privateBrokerDir(base string, p *ossandbox.Policy) (string, error) {
	roots := slices.Concat(p.Writable, p.Unlocked, p.Unprotected, []string{p.StateDir})
	if p.OtherStateDir != "" {
		roots = append(roots, p.OtherStateDir)
	}
	if !filepath.IsAbs(base) || filepath.Clean(base) != base {
		return "", errors.New("invalid broker directory")
	}
	var dirs []string
	for dir := base; ; dir = filepath.Dir(dir) {
		dirs = append(dirs, dir)
		if dir == "/" {
			break
		}
	}
	var ancestors []os.FileInfo
	// Verify each parent before trusting its child.
	for _, dir := range slices.Backward(dirs) {
		info, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		uid := int(info.Sys().(*syscall.Stat_t).Uid)
		if !info.IsDir() || (uid != os.Geteuid() && uid != 0) || info.Mode().Perm()&0o022 != 0 ||
			(dir == base && (uid != os.Geteuid() || info.Mode().Perm() != 0o700)) {
			return "", fmt.Errorf("broker directory %s has unsafe ownership, type or permissions", dir)
		}
		if err := noBrokerACL(dir); err != nil {
			return "", err
		}
		ancestors = append(ancestors, info)
	}
	for _, root := range roots {
		if !filepath.IsAbs(root) || filepath.Clean(root) != root {
			return "", fmt.Errorf("unresolved sandbox policy path %q", root)
		}
		// Compare file identities as well as spellings: /tmp is /private/tmp, and APFS has firmlinks.
		info, err := os.Stat(root)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if (info != nil && slices.ContainsFunc(ancestors, func(a os.FileInfo) bool { return os.SameFile(a, info) })) ||
			brokerUnder(base, root) || brokerUnder("/System/Volumes/Data"+base, root) {
			return "", fmt.Errorf("broker directory is in a writable or state root: %s", root)
		}
	}
	// A surviving sandboxed descendant must never regain access through reuse of its old socket name.
	dir := filepath.Join(base, "pw-broker-"+rand.Text())
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	// Also exclude a missing writable carve-out under this new directory.
	for _, root := range roots {
		if brokerUnder(root, dir) || brokerUnder(root, "/System/Volumes/Data"+dir) {
			return "", errors.Join(errors.New("broker directory overlaps a sandbox policy root"), os.Remove(dir))
		}
	}
	return dir, nil
}

func brokerUnder(path, root string) bool {
	path, root = pathfold.Fold(path), pathfold.Fold(root)
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}

// POSIX modes alone don't exclude an inherited macOS ACL. getattrlist returns a zero-length attrreference for no ACL.
func noBrokerACL(path string) error {
	p, err := unix.BytePtrFromString(path)
	if err != nil {
		return err
	}
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
	var result struct {
		Size, Offset, Length uint32
	}
	// Neither x/sys nor the standard library wraps getattrlist in libSystem. A failed call or an unexpected layout refuses the broker.
	_, _, errno := syscall.Syscall6(unix.SYS_GETATTRLIST, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&result)), unsafe.Sizeof(result), unix.FSOPT_NOFOLLOW|unix.FSOPT_REPORT_FULLSIZE, 0) //nolint:staticcheck // see above
	if errno != 0 {
		return fmt.Errorf("couldn't verify broker directory ACL on %s: %w", path, errno)
	}
	if result.Size != uint32(unsafe.Sizeof(result)) || result.Offset != 8 || result.Length != 0 {
		return fmt.Errorf("broker directory %s has an extended ACL", path)
	}
	return nil
}
