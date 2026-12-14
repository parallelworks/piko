package ossandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// mount is one step of bubblewrap's arguments, and the folder it mounts, if any.
type mount struct {
	args     []string
	path     string
	writable bool
	// hides is set on a tmpfs standing in for what the command mustn't read, such as pw's state.
	hides bool
}

// bwrapArgs are bubblewrap's arguments running shell -c command in dir under p, with the seccomp filter read from file descriptor seccompFD. A path that doesn't exist is left out, as bubblewrap would make it on the host to mount over, but for p.Dirs.
func bwrapArgs(p Policy, dir string, seccompFD int, stat func(string) (fs.FileInfo, error), command ...string) ([]string, error) {
	args := []string{"--new-session", "--die-with-parent", "--unshare-user", "--unshare-pid", "--unshare-ipc", "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc"}
	if !p.Network {
		args = append(args, "--unshare-net")
	}
	var statErr error
	exists := func(path string) bool {
		_, err := stat(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) && statErr == nil {
			statErr = fmt.Errorf("stat policy path %q: %w", path, err)
		}
		return err == nil
	}
	// Later mounts cover earlier ones, so each carve-out follows the mount it carves.
	var mounts []mount
	bind := func(writable bool, paths []string) {
		flag := "--ro-bind"
		if writable {
			flag = "--bind"
		}
		for _, path := range paths {
			switch {
			case !writable && (!writableAt(mounts, path) || coversHidden(mounts, path)):
				// A read-only mount is needed only where the command could write. Elsewhere, such as at /proc or over pw's state, which a .git file a command wrote can name, it would bring back the host's.
			case exists(path):
				mounts = append(mounts, mount{args: []string{flag, path, path}, path: path, writable: writable})
			case !writable && slices.Contains(p.Dirs, path):
				// bubblewrap finds a bind's source before it makes anything, so an empty read-only tmpfs stands in for the folder it makes.
				top := topMissing(path, exists)
				mounts = append(mounts, mount{args: []string{"--tmpfs", top, "--remount-ro", top}, path: top})
			}
		}
	}
	bind(true, p.Writable)
	bind(false, p.Locked)
	inState, outside := split(p.Unlocked, p.StateDir)
	var state []string
	switch {
	case p.StateDir != "" && exists(p.StateDir):
		// An empty folder over pw's state hides every socket in it, one bound later included; a socket on a read-only mount still connects.
		mounts = append(mounts, mount{args: []string{"--tmpfs", p.StateDir}, path: p.StateDir, hides: true})
		for _, path := range p.StateReadable {
			if exists(path) {
				mounts = append(mounts, mount{args: []string{"--ro-bind", path, path}, path: path})
			}
		}
		bind(true, inState)
		mounts = append(mounts, mount{args: []string{"--remount-ro", p.StateDir}})
		state = []string{p.StateDir}
	case p.StateDir != "" && writableAt(mounts, p.StateDir):
		// A command could otherwise make pw's state, such as the hooks it trusts, before pw does.
		top := topMissing(p.StateDir, exists)
		mounts = append(mounts, mount{args: []string{"--tmpfs", top, "--remount-ro", top}, path: top, hides: true})
		state = []string{p.StateDir}
	}
	bind(true, outside)
	bind(false, p.Protected)
	bind(true, p.Unprotected)
	// No worktree or read exceptions apply to the other daemon's state.
	if path := p.OtherStateDir; path != "" {
		if present := exists(path); present || writableAt(mounts, path) {
			state = append(state, path)
			if !present {
				path = topMissing(path, exists)
			}
			mounts = append(mounts, mount{args: []string{"--tmpfs", path, "--remount-ro", path}, path: path, hides: true})
		}
	}
	bind(false, p.Git)
	bind(false, p.Programs)

	// A mount lands on where a link leads, so the link itself stays as writable as its folder.
	for _, link := range p.Links {
		if writableAt(mounts, link) {
			return nil, fmt.Errorf("bubblewrap can't keep %s, a symbolic link on the way to what pw protects, from being replaced", link)
		}
	}
	for _, m := range holdFolders(mounts, slices.Concat(p.Locked, state, p.Protected, p.Git, p.Programs), exists) {
		args = append(args, m.args...)
	}
	if statErr != nil {
		return nil, statErr
	}
	args = append(args, "--seccomp", strconv.Itoa(seccompFD), "--chdir", dir, "--")
	return append(args, command...), nil
}

// holdFolders adds to mounts a mount of each existing folder above a protected path on itself, right after the mount that makes it writable, so renaming it fails as renaming a mount point does: renamed, it would carry the path's mount away and leave a writable folder in its place.
func holdFolders(mounts []mount, protected []string, exists func(string) bool) []mount {
	held := map[int][]string{}
	folders := ancestors(protected...)
	slices.SortStableFunc(folders, func(a, b string) int { return strings.Count(a, "/") - strings.Count(b, "/") })
	for _, folder := range folders {
		at := deciding(mounts, folder)
		if at >= 0 && mounts[at].writable && mounts[at].path != folder && exists(folder) {
			held[at] = append(held[at], folder)
		}
	}
	var out []mount
	for i, m := range mounts {
		out = append(out, m)
		for _, folder := range held[i] {
			out = append(out, mount{args: []string{"--bind", folder, folder}, path: folder, writable: true})
		}
	}
	return out
}

// topMissing is the topmost of path and the folders above it that don't exist: bubblewrap makes them all to mount over path, and one made above the mount would be no mount point, so renaming it would carry the mount away.
func topMissing(path string, exists func(string) bool) string {
	for parent := filepath.Dir(path); parent != path && !exists(parent); parent = filepath.Dir(path) {
		path = parent
	}
	return path
}

// deciding is the index of the last of mounts holding path, which decides whether it can be written, or -1.
func deciding(mounts []mount, path string) int {
	for i, m := range slices.Backward(mounts) {
		if m.path != "" && within(path, m.path) {
			return i
		}
	}
	return -1
}

// coversHidden reports whether a mount at path would cover a tmpfs mounts hide something under.
func coversHidden(mounts []mount, path string) bool {
	return slices.ContainsFunc(mounts, func(m mount) bool { return m.hides && within(m.path, path) })
}

// writableAt reports whether path lies in a writable folder once mounts are made.
func writableAt(mounts []mount, path string) bool {
	at := deciding(mounts, path)
	return at >= 0 && mounts[at].writable
}

// split parts paths into those under dir and the rest.
func split(paths []string, dir string) (under, rest []string) {
	for _, path := range paths {
		if dir != "" && within(path, dir) {
			under = append(under, path)
		} else {
			rest = append(rest, path)
		}
	}
	return under, rest
}
