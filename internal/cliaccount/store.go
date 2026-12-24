// Package cliaccount keeps several sign-ins of another program's CLI on this computer, each in a profile folder of its own beside the CLI's existing login.
package cliaccount

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/atomicfile"
)

// Default names the CLI's existing login, which has no profile folder.
const Default = "default"

const labelFile = ".piko-account-label"

// Store is one CLI's profiles.
type Store struct {
	// Dir is the folder in piko's config directory that holds the profiles.
	Dir string
	// ErrDefault refuses an operation on the CLI's existing login.
	ErrDefault error
	// ErrInvalidName refuses a name no profile can have.
	ErrInvalidName error
	// ErrNameTaken refuses a name another profile goes by.
	ErrNameTaken error
	// OneSpelling refuses a new profile whose name is another spelling of default or of a profile there is, which callers that compare by Key would take for that account.
	OneSpelling bool
}

func Name(name string) string {
	if name == "" {
		return Default
	}
	return name
}

// Key is what every spelling of a profile's name has in common: a disk that ignores case, as Windows ignores trailing dots, opens one folder for them all.
func Key(name string) string { return strings.ToLower(strings.TrimRight(Name(name), ".")) }

func ValidName(name string) bool {
	return name != "" && len(name) <= 64 && name != "." && name != ".." && !strings.HasSuffix(name, ".lock") && strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.@") == ""
}

// Directory is the folder of the profile name, whether or not it exists.
func (s Store) Directory(name string) (string, error) {
	if Name(name) == Default {
		return "", s.ErrDefault
	}
	if !ValidName(name) {
		return "", s.ErrInvalidName
	}
	return appdirs.ConfigPath(s.Dir, "accounts", name)
}

// Same reports whether two names open one profile. Only the filesystem knows: work and WORK are one
// directory where it ignores case and two where it doesn't.
func (s Store) Same(a, b string) bool {
	if Name(a) == Name(b) {
		return true
	}
	first, ok := s.info(a)
	if !ok {
		return false
	}
	second, ok := s.info(b)
	return ok && os.SameFile(first, second)
}

func (s Store) info(name string) (fs.FileInfo, bool) {
	dir, err := s.Directory(name)
	if err != nil {
		return nil, false
	}
	info, err := os.Lstat(dir)
	return info, err == nil && info.IsDir()
}

// Names lists the existing login, then the profiles in order.
func (s Store) Names() ([]string, error) {
	root, err := appdirs.ConfigPath(s.Dir, "accounts")
	if err != nil {
		return nil, err
	}
	names := []string{Default}
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return names, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != Default {
			if _, err := s.Directory(entry.Name()); err == nil {
				names = append(names, entry.Name())
			}
		}
	}
	slices.Sort(names[1:])
	return names, nil
}

// Create makes the profile's folder unless it exists.
func (s Store) Create(ctx context.Context, name string) error {
	dir, err := s.Directory(name)
	if err != nil {
		return err
	}
	releaseNames, err := s.lockNames(ctx)
	if err != nil {
		return err
	}
	defer releaseNames()
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	names, err := s.Names()
	if err != nil {
		return err
	}
	for _, other := range names {
		if s.OneSpelling && Key(other) == Key(name) || strings.EqualFold(s.Label(other), name) {
			return s.ErrNameTaken
		}
	}
	return os.MkdirAll(dir, 0o700)
}

// Label is the name the user gave a profile, "" while it goes by its own.
func (s Store) Label(name string) string {
	dir, err := s.Directory(name)
	if err != nil {
		return ""
	}
	path := filepath.Join(dir, labelFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 65))
	label := string(data)
	if err != nil || !ValidName(label) || strings.EqualFold(label, Default) || label == name {
		return ""
	}
	return label
}

// DisplayNames maps each profile with a label to it, leaving out one another profile already goes by.
func (s Store) DisplayNames(names []string) map[string]string {
	labels := make(map[string]string)
	ids := make(map[string]string, len(names))
	for _, name := range names {
		key := strings.ToLower(name)
		if _, exists := ids[key]; exists {
			ids[key] = ""
		} else {
			ids[key] = name
		}
	}
	for _, name := range names {
		label := s.Label(name)
		if label == "" {
			continue
		}
		key := strings.ToLower(label)
		if id, exists := ids[key]; !exists || id == name {
			labels[name] = label
			ids[key] = name
		}
	}
	return labels
}

// Rename changes the name a profile is shown by; its folder keeps the name requests use.
func (s Store) Rename(ctx context.Context, name, label string) error {
	if Name(name) == Default || (label != name && strings.EqualFold(label, Default)) {
		return s.ErrDefault
	}
	dir, err := s.Directory(name)
	if err != nil {
		return err
	}
	if !ValidName(label) {
		return s.ErrInvalidName
	}
	releaseProfile, err := s.LockProfile(ctx, name)
	if err != nil {
		return err
	}
	defer releaseProfile()
	releaseNames, err := s.lockNames(ctx)
	if err != nil {
		return err
	}
	defer releaseNames()
	if err := ctx.Err(); err != nil {
		return err
	}
	names, err := s.Names()
	if err != nil {
		return err
	}
	if !slices.Contains(names, name) {
		return fs.ErrNotExist
	}
	path := filepath.Join(dir, labelFile)
	if label == name {
		if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	for _, other := range names {
		if other != name && (strings.EqualFold(other, label) || strings.EqualFold(s.Label(other), label)) {
			return s.ErrNameTaken
		}
	}
	return atomicfile.WriteFile(path, []byte(label), 0o600)
}

func (s Store) lockNames(ctx context.Context) (func(), error) {
	return lockFile(ctx, s.Dir, "profiles")
}

// LockProfile keeps other processes from renaming or removing the profile until its release.
func (s Store) LockProfile(ctx context.Context, name string) (func(), error) {
	return lockFile(ctx, s.Dir, "profile-locks", "profile-"+Key(name))
}

func lockFile(ctx context.Context, parts ...string) (func(), error) {
	path, err := appdirs.ConfigFile(parts...)
	if err != nil {
		return nil, err
	}
	return appdirs.AcquireFileLockContext(ctx, path)
}
