package claudecode

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/procgroup"
)

var (
	ErrDefaultAccount     = errors.New("default is your existing Claude login; sign out with `claude auth logout`")
	ErrInvalidAccountName = errors.New("account names must contain 1–64 letters, numbers, dots, @, hyphens or underscores, cannot be . or .., and cannot end in .lock")
	ErrSignOutFailed      = errors.New("Claude Code did not sign the account out")
)

type signOutError struct{ error }

func (e signOutError) Is(target error) bool { return target == ErrSignOutFailed }
func (e signOutError) Unwrap() error        { return e.error }

func AccountName(name string) string {
	if name == "" {
		return "default"
	}
	return name
}

func validAccountName(name string) bool {
	return name != "" && len(name) <= 64 && name != "." && name != ".." && !strings.HasSuffix(name, ".lock") && strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.@") == ""
}

func accountDirectory(name string) (string, error) {
	if name == "" || name == "default" {
		return "", ErrDefaultAccount
	}
	if !validAccountName(name) {
		return "", ErrInvalidAccountName
	}
	return appdirs.ConfigPath("claude-code", "accounts", name)
}

func CreateAccountConfig(ctx context.Context, name string) (Config, error) {
	if AccountName(name) != "default" {
		dir, err := accountDirectory(name)
		if err != nil {
			return Config{}, err
		}
		if err := createAccountDirectory(ctx, name, dir); err != nil {
			return Config{}, err
		}
	}
	return AccountConfig(name)
}

func AccountConfig(name string) (Config, error) {
	cfg := Config{Binary: "claude"}
	if AccountName(name) == "default" {
		return cfg, nil
	}
	dir, err := accountDirectory(name)
	if err != nil {
		return cfg, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return cfg, fmt.Errorf("Claude account %q is not on this computer; select another with /claude-code: %w", name, err)
		}
		return cfg, fmt.Errorf("Claude account %q is unavailable: %w", name, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return cfg, fmt.Errorf("Claude account %q must be a local directory", name)
	}
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		if key != "CLAUDE_CONFIG_DIR" && key != "CLAUDE_CODE_OAUTH_TOKEN" {
			cfg.Env = append(cfg.Env, value)
		}
	}
	cfg.Env = append(cfg.Env, "CLAUDE_CONFIG_DIR="+dir)
	return cfg, nil
}

// SameProfile reports whether two account names open one profile. Only the filesystem knows: work and WORK are one
// directory where it ignores case and two where it doesn't.
func SameProfile(a, b string) bool {
	if AccountName(a) == AccountName(b) {
		return true
	}
	first, ok := profileInfo(a)
	if !ok {
		return false
	}
	second, ok := profileInfo(b)
	return ok && os.SameFile(first, second)
}

func profileInfo(name string) (fs.FileInfo, bool) {
	dir, err := accountDirectory(name)
	if err != nil {
		return nil, false
	}
	info, err := os.Lstat(dir)
	return info, err == nil && info.IsDir()
}

func Accounts() ([]string, error) {
	root, err := appdirs.ConfigPath("claude-code", "accounts")
	if err != nil {
		return nil, err
	}
	names := []string{"default"}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return names, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != "default" {
			if _, err := accountDirectory(entry.Name()); err == nil {
				names = append(names, entry.Name())
			}
		}
	}
	slices.Sort(names[1:])
	return names, nil
}

// RemoveAccount signs a PW profile out with the official CLI, then deletes it unless free reports it went into use meanwhile.
func RemoveAccount(ctx context.Context, name string, policy Policy, free func() error) error {
	if AccountName(name) == "default" {
		return ErrDefaultAccount
	}
	dir, err := accountDirectory(name)
	if err != nil {
		return err
	}
	release, err := lockAccountProfile(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	cfg, err := AccountConfig(name)
	if err != nil {
		return err
	}
	cfg.Policy = policy
	logoutCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	logout, err := command(logoutCtx, cfg, "auth", "logout")
	if err != nil {
		return err
	}
	logout.Cancel = func() error { return procgroup.Kill(logout) }
	logout.WaitDelay = 2 * time.Second
	logoutErr := logout.Run()
	// Deleting a profile that is still signed in would leave its credential behind, in the keychain on macOS.
	if _, err := SubscriptionStatus(ctx, cfg); !errors.Is(err, ErrSignInRequired) {
		if cause := errors.Join(logoutErr, err); cause != nil {
			return signOutError{fmt.Errorf("Claude account %q was not removed because signing out failed: %w", name, cause)}
		}
		return signOutError{fmt.Errorf("Claude account %q is still signed in after `claude auth logout`, so it was not removed", name)}
	}
	if err := free(); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func LoginCommand(ctx context.Context, name string, policy Policy) (*exec.Cmd, error) {
	// Before AccountConfig creates the profile, so a refused sign-in leaves no empty account behind.
	if err := (Config{Policy: policy}).allowed(ctx); err != nil {
		return nil, err
	}
	cfg, err := CreateAccountConfig(ctx, name)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, executable("claude"), "auth", "login")
	cmd.Env = environment(cfg)
	return cmd, nil
}

func TranscriptPath(cfg Config, reported string) string {
	// Explicit-path resume appends to its source; SessionStart reports a path in the selected profile instead.
	if cfg.Resume && cfg.TranscriptPath != "" {
		return cfg.TranscriptPath
	}
	if filepath.IsAbs(reported) && filepath.Base(reported) == cfg.SessionID+".jsonl" {
		dir, err := configDirectory(cfg)
		if err != nil {
			return ""
		}
		rel, err := filepath.Rel(filepath.Join(dir, "projects"), reported)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return reported
		}
	}
	return ""
}

func FindTranscript(cfg Config, id string) (string, error) {
	if strings.ContainsAny(id, "/\\*?[]") || id == "" {
		return "", errors.New("invalid Claude session identity")
	}
	dir, err := configDirectory(cfg)
	if err != nil {
		return "", err
	}
	matches, err := filepath.Glob(filepath.Join(dir, "projects", "*", id+".jsonl"))
	if err != nil {
		return "", err
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("cannot locate Claude conversation %s in its account; resume it with the original login first", id)
	}
	return filepath.Abs(matches[0])
}

func configDirectory(cfg Config) (string, error) {
	dir := ""
	for _, value := range environment(cfg) {
		if k, v, ok := strings.Cut(value, "="); ok && k == "CLAUDE_CONFIG_DIR" {
			dir = v
		}
	}
	if dir != "" {
		return filepath.Abs(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude"), nil
}
