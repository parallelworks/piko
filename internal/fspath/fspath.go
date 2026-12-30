// Package fspath resolves paths through their symbolic links, expands a leading ~ and checks whether they lie under given directories.
package fspath

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
)

// ResolveSandboxed is requestedPath, read from workspace, resolved as CanonicalizeAncestor resolves it; outside the workspace it returns the resolved path along with the error.
func ResolveSandboxed(workspace, requestedPath string) (string, error) {
	root := Canonicalize(workspace)
	resolved := CanonicalizeAncestor(Abs(root, requestedPath))
	if resolved != root && !strings.HasPrefix(resolved, root+string(filepath.Separator)) {
		return resolved, fmt.Errorf("%s is outside the workspace %s", resolved, root)
	}
	return resolved, nil
}

// CanonicalizeAncestor resolves the symbolic links of the longest leading part of p whose links resolve, p itself included, and keeps what follows by name, such as a dangling link or a part it can't read; when no part resolves, it returns p as given, not cleaned.
func CanonicalizeAncestor(p string) string {
	dir := filepath.Clean(p)
	var missing []string
	for {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			slices.Reverse(missing)
			return filepath.Join(resolved, strings.Join(missing, string(filepath.Separator)))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return p
		}
		missing = append(missing, filepath.Base(dir))
		dir = parent
	}
}

// Canonicalize is p cleaned and its symbolic links resolved; when p doesn't resolve, as when it doesn't exist, it is p cleaned.
func Canonicalize(p string) string {
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}

// Walk is p read from dir as the filesystem reads it: from dir's real path, one part at a time, following a link before the next part, so a .. after a link leaves the folder the link leads to, where Abs would drop the link. A part that doesn't exist, and what follows it, is kept by name. Each part is read from the real path the parts before it led to, so a long p costs one lookup a part.
func Walk(dir, p string) string {
	cur := CanonicalizeAncestor(dir)
	if p = Native(p); filepath.IsAbs(p) {
		vol := filepath.VolumeName(p)
		cur, p = vol+string(filepath.Separator), p[len(vol):]
	}
	// missing counts the parts at the end of cur that don't resolve, under which nothing else can.
	missing := 0
	for part := range strings.SplitSeq(filepath.ToSlash(p), "/") {
		switch part {
		case "", ".":
		case "..":
			cur, missing = filepath.Dir(cur), max(missing-1, 0)
		default:
			next := filepath.Join(cur, part)
			if missing > 0 {
				cur, missing = next, missing+1
				continue
			}
			switch info, err := os.Lstat(next); {
			case err != nil:
				cur, missing = next, 1
			case info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0:
				cur = CanonicalizeAncestor(next)
			default:
				cur = next
			}
		}
	}
	// EvalSymlinks spells the path as the filesystem does, as on Windows, where it corrects a part's case.
	return CanonicalizeAncestor(cur)
}

// driveSpelling matches an absolute path on a Windows drive, slash-separated: C:/Users, /C:/Users as in a file URL, Git's bash's /c/Users, WSL's /mnt/c/Users and Cygwin's /cygdrive/c/Users.
var driveSpelling = regexp.MustCompile(`(?s)^(?:/*([a-zA-Z]):|/+(?:mnt/+|(?:proc/+)?cygdrive/+)?([a-zA-Z]))(/.*)?$`)

// driveMounts are the folders besides / that hold the drives.
var driveMounts = regexp.MustCompile(`^/+(?:mnt|(?:proc/+)?cygdrive)/+`)

// CutDrive splits a slash-separated path on a Windows drive, however bash there spells it, into the drive, as in C:, and the path on it from its root.
func CutDrive(p string) (drive, rest string, ok bool) {
	if device, ok := strings.CutPrefix(p, "//?/"); ok {
		p = "/" + device
	} else if device, ok := strings.CutPrefix(p, "//./"); ok {
		p = "/" + device
	}
	// Two slashes start a server's name, as in //c/share.
	server := strings.HasPrefix(p, "//") && !strings.HasPrefix(p, "///")
	m := driveSpelling.FindStringSubmatch(p)
	if m == nil && !server {
		m = driveSpelling.FindStringSubmatch(Climb(p))
	}
	if m == nil || server && m[1] == "" {
		return "", "", false
	}
	return strings.ToUpper(m[1]+m[2]) + ":", cmp.Or(m[3], "/"), true
}

// Climb is a slash-separated absolute path from its last .. that leads back to bash's /, as /d/x is of /c/Users/../../d/x, reading no links; one that never climbs there is p.
func Climb(p string) string {
	if !strings.HasPrefix(p, "/") {
		return p
	}
	climbed, depth := p, 0
	for rest := driveMounts.ReplaceAllString(p, "/"); rest != ""; {
		var part string
		part, rest, _ = strings.Cut(rest, "/")
		switch part {
		case "", ".":
		case "..":
			if depth = max(depth-1, 0); depth == 0 {
				climbed = "/" + strings.TrimLeft(rest, "/")
			}
		default:
			depth++
		}
	}
	return climbed
}

// unquotedDrive matches a glob starting with a drive and a lone backslash, as an unquoted $USERPROFILE leaves one.
var unquotedDrive = regexp.MustCompile(`^[a-zA-Z]:\\`)

// GlobSlashes is a Windows glob with slashes for the backslashes that separate its folders, as no file name there holds one: a quoted one is doubled, and after an unquoted drive bash takes each for a quote, where a program that expands the glob itself doesn't.
func GlobSlashes(glob string) string {
	glob = strings.ReplaceAll(glob, `\\`, "/")
	if unquotedDrive.MatchString(glob) {
		glob = strings.ReplaceAll(glob, `\`, "/")
	}
	return glob
}

// Native is p as this system spells it: on Windows, bash's /c/Users is C:\Users. Elsewhere it is p.
func Native(p string) string {
	if runtime.GOOS != "windows" {
		return p
	}
	if drive, rest, ok := CutDrive(filepath.ToSlash(p)); ok {
		return drive + filepath.FromSlash(rest)
	}
	return p
}

// BashPath is p as Git's bash spells it: on Windows, C:\Users is /c/Users. Elsewhere, and for a path on a server or device, it is p, with forward slashes.
func BashPath(p string) string {
	p = filepath.ToSlash(p)
	if runtime.GOOS != "windows" || strings.HasPrefix(p, "//") {
		return p
	}
	if drive, rest, ok := CutDrive(p); ok {
		return "/" + strings.ToLower(drive[:1]) + strings.TrimSuffix(rest, "/")
	}
	return p
}

// Join is where a shell in dir finds p, cleaned; it doesn't look at the filesystem. On Windows Git's bash holds the drives in /, so ../../d from C:\Users is D:\ to it and the programs it comes with, where Abs, native programs and a path spelled C:/ stop at C:\. A path on no drive, such as / itself, stays as bash spells it.
func Join(dir, p string) string {
	joined := Abs(dir, p)
	from := filepath.ToSlash(p)
	if runtime.GOOS != "windows" || filepath.VolumeName(strings.TrimLeft(from, "/")) != "" {
		return joined
	}
	if !strings.HasPrefix(from, "/") {
		from = strings.TrimSuffix(BashPath(dir), "/") + "/" + from
	}
	if strings.HasPrefix(from, "//") && !strings.HasPrefix(from, "///") {
		return joined
	}
	return Native(path.Clean(from))
}

// Abs is p, read from dir when relative, cleaned; it doesn't look at the filesystem.
func Abs(dir, p string) string {
	if p = Native(p); !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p)
}

// InEach is name in each folder in dir, but where it is missing, as filepath.Glob finds dir/*/name. It takes dir as it is, where Glob reads a [ or \ in it as part of the pattern and finds nothing. Unlike Glob, it keeps a path it can't check, as in a folder this user can't enter.
func InEach(dir, name string) []string {
	// ReadDir returns what it read before an error.
	entries, _ := os.ReadDir(dir)
	var paths []string
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name(), name)
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		paths = append(paths, path)
	}
	return paths
}

// UnderAnyRoot reports whether path is under one of roots, as UnderRoot reads it.
func UnderAnyRoot(path string, roots []string) bool {
	return slices.ContainsFunc(roots, func(root string) bool { return UnderRoot(path, root) })
}

// UnderRoot reports whether path is root or starts with root and a separator, comparing them as given, neither cleaned nor resolved.
// Case is folded because a case-insensitive filesystem makes .Agents the same directory.
func UnderRoot(path, root string) bool {
	if len(path) < len(root) || !strings.EqualFold(path[:len(root)], root) {
		return false
	}
	return len(path) == len(root) || path[len(root)] == filepath.Separator
}

// Within reports whether path is root or inside it, comparing the two cleaned but without resolving links. It takes root first, as filepath.Rel does. UnderRoot takes path first, compares the two as given and folds case on every system; Within tells .Agents from .agents except on Windows, where filepath.Rel folds case too.
func Within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ExpandTilde resolves a leading ~ or ~/ to the user's home directory so an image ref like @~/Downloads/shot.png works. Any other p, such as ~user, is returned as given, and so is every p when the home directory is unknown.
func ExpandTilde(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	return filepath.Join(home, p[2:])
}

// ExpandFrom expands a leading ~ in p, as ExpandTilde does, and resolves a still-relative p against dir. Unlike Abs, it returns an absolute p uncleaned and doesn't read bash's /c/Users as a Windows drive.
func ExpandFrom(dir, p string) string {
	p = ExpandTilde(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return p
}
