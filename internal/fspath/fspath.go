// Package fspath resolves paths through their symbolic links and checks whether they lie under given directories.
package fspath

import (
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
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
	} else if q, ok := fromRoot(p); ok && cur == string(filepath.Separator) {
		return Walk(cur, q)
	}
	// missing counts the parts at the end of cur that don't resolve, under which nothing else can.
	missing := 0
	parts := strings.Split(filepath.ToSlash(p), "/")
	for i, part := range parts {
		switch part {
		case "", ".":
		case "..":
			if filepath.Dir(cur) == cur {
				if q, ok := fromRoot(strings.Join(parts[i+1:], "/")); ok {
					return Walk(cur, q)
				}
			}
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
	var m []string
	if strings.HasPrefix(p, "/") && !server {
		if rest, ok := climbed(driveMounts.ReplaceAllString(p, "/")); ok {
			m = driveSpelling.FindStringSubmatch("/" + rest)
		}
	}
	if m == nil {
		m = driveSpelling.FindStringSubmatch(p)
	}
	if m == nil || server && m[1] == "" {
		return "", "", false
	}
	return strings.ToUpper(m[1]+m[2]) + ":", cmp.Or(m[3], "/"), true
}

// climbed is what follows the last .. that takes a slash-separated absolute path back to /, as c/Users does in /usr/../c/Users.
func climbed(p string) (after string, ok bool) {
	depth := 0
	for rest := p; rest != ""; {
		var part string
		part, rest, _ = strings.Cut(rest, "/")
		switch part {
		case "", ".":
		case "..":
			if depth = max(depth-1, 0); depth == 0 {
				after, ok = rest, true
			}
		default:
			depth++
		}
	}
	return after, ok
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

// fromRoot is p read from bash's / on Windows, when that leads to a drive.
func fromRoot(p string) (string, bool) {
	if runtime.GOOS != "windows" {
		return "", false
	}
	q := Native("/" + filepath.ToSlash(p))
	return q, filepath.IsAbs(q)
}

// Join is the relative p read from dir, cleaned; it doesn't look at the filesystem. On Windows a .. above a drive leaves it for bash's /, which holds the drives, so ../../d from C:\Users is D:\, and .. from C:\ is / itself.
func Join(dir, p string) string {
	joined := filepath.Join(dir, p)
	if runtime.GOOS != "windows" {
		return joined
	}
	from := filepath.ToSlash(dir)
	if drive, rest, ok := CutDrive(from); ok {
		from = "/" + drive[:1] + rest
	} else if filepath.VolumeName(dir) != "" {
		return joined
	}
	if p := Native(path.Join(from, filepath.ToSlash(p))); p == "/" || filepath.IsAbs(p) {
		return p
	}
	return joined
}

// Abs is p, read from dir when relative, cleaned; it doesn't look at the filesystem.
func Abs(dir, p string) string {
	if p = Native(p); !filepath.IsAbs(p) {
		p = Join(dir, p)
	}
	return filepath.Clean(p)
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
