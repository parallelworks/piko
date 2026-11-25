package podsources

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

// ErrTooLarge is an archive past the size the platform allows the session.
var ErrTooLarge = errors.New("the files are larger than the session allows")

// Pack writes the file or folder at name, a path in root, to w as a tar archive. Symbolic links are kept as links
// and not followed.
func Pack(root, name string, w io.Writer) error {
	rel, err := archivePath(name)
	if err != nil {
		return err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	tw := tar.NewWriter(w)
	walk := fs.WalkDir(dir.FS(), rel, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			if link, err = dir.Readlink(p); err != nil {
				return err
			}
		} else if !info.Mode().IsRegular() && !info.IsDir() {
			return nil
		}
		header, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		header.Name = p
		if info.IsDir() {
			header.Name += "/"
		}
		header.Uname, header.Gname = "", ""
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := dir.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		// A file still being written goes in at the size its header gave.
		_, err = io.Copy(tw, io.LimitReader(f, header.Size))
		return err
	})
	if walk != nil {
		return walk
	}
	return tw.Close()
}

// Unpack writes the tar archive read from r into the folder into, a path in root, which it creates. It takes
// folders and regular files only, refuses any entry that would land outside the folder, and stops once more than
// maxBytes of file contents arrive.
func Unpack(root, into string, r io.Reader, maxBytes int64) error {
	base, err := archivePath(into)
	if err != nil {
		return err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.MkdirAll(base, 0o755); err != nil {
		return err
	}
	// Rooted at the folder, so a link in it can't carry a write elsewhere in the work directory.
	folder, err := dir.OpenRoot(base)
	if err != nil {
		return err
	}
	defer folder.Close()
	remaining := maxBytes
	tr := tar.NewReader(r)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		target, err := archivePath(header.Name)
		if err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := folder.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if header.Size > remaining {
				return ErrTooLarge
			}
			if err := folder.MkdirAll(path.Dir(target), 0o755); err != nil {
				return err
			}
			if err := writeEntry(folder, target, fs.FileMode(header.Mode)&0o755|0o600, tr, header.Size); err != nil {
				return err
			}
			remaining -= header.Size
		}
	}
}

func writeEntry(dir *os.Root, name string, mode fs.FileMode, r io.Reader, size int64) error {
	f, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(f, r, size); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// archivePath is name as a path in a root: relative, cleaned, and not leaving it.
func archivePath(name string) (string, error) {
	clean := path.Clean(strings.TrimPrefix(name, "./"))
	if name == "" || path.IsAbs(name) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%q isn't a path in the work directory", name)
	}
	return clean, nil
}
