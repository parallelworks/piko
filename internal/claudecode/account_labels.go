package claudecode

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

const accountLabelFile = ".piko-account-label"

var ErrAccountNameTaken = errors.New("another Claude account already uses this name")

func AccountLabel(name string) string {
	dir, err := accountDirectory(name)
	if err != nil {
		return ""
	}
	path := filepath.Join(dir, accountLabelFile)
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
	if err != nil || !validAccountName(label) || strings.EqualFold(label, "default") || label == name {
		return ""
	}
	return label
}

func AccountDisplayNames(names []string) map[string]string {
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
		label := AccountLabel(name)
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

func RenameAccount(ctx context.Context, name, label string) error {
	if AccountName(name) == "default" || (label != name && strings.EqualFold(label, "default")) {
		return ErrDefaultAccount
	}
	dir, err := accountDirectory(name)
	if err != nil {
		return err
	}
	if !validAccountName(label) {
		return ErrInvalidAccountName
	}
	releaseProfile, err := lockAccountProfile(ctx, name)
	if err != nil {
		return err
	}
	defer releaseProfile()
	releaseNames, err := lockAccountNames(ctx)
	if err != nil {
		return err
	}
	defer releaseNames()
	if err := ctx.Err(); err != nil {
		return err
	}
	names, err := Accounts()
	if err != nil {
		return err
	}
	if !slices.Contains(names, name) {
		return fs.ErrNotExist
	}
	path := filepath.Join(dir, accountLabelFile)
	if label == name {
		if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	for _, other := range names {
		if other != name && (strings.EqualFold(other, label) || strings.EqualFold(AccountLabel(other), label)) {
			return ErrAccountNameTaken
		}
	}
	return atomicfile.WriteFile(path, []byte(label), 0600)
}

func lockAccountNames(ctx context.Context) (func(), error) {
	return lockAccountFile(ctx, "claude-code", "profiles")
}

func lockAccountProfile(ctx context.Context, name string) (func(), error) {
	return lockAccountFile(ctx, "claude-code", "profile-locks", "profile-"+strings.ToLower(strings.TrimRight(name, ".")))
}

func lockAccountFile(ctx context.Context, parts ...string) (func(), error) {
	path, err := appdirs.ConfigFile(parts...)
	if err != nil {
		return nil, err
	}
	return appdirs.AcquireFileLockContext(ctx, path)
}

func createAccountDirectory(ctx context.Context, name, dir string) error {
	releaseNames, err := lockAccountNames(ctx)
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
	names, err := Accounts()
	if err != nil {
		return err
	}
	for _, other := range names {
		if strings.EqualFold(AccountLabel(other), name) {
			return ErrAccountNameTaken
		}
	}
	return os.MkdirAll(dir, 0700)
}
