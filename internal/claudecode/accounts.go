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

	"github.com/parallelworks/piko/internal/cliaccount"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/procgroup"
)

var (
	ErrDefaultAccount     = errors.New("default is your existing Claude login; sign out with `claude auth logout`")
	ErrInvalidAccountName = errors.New("account names must contain 1–64 letters, numbers, dots, @, hyphens or underscores, cannot be . or .., and cannot end in .lock")
	ErrSignOutFailed      = errors.New("Claude Code did not sign the account out")
)

// accounts are the Claude Code logins piko keeps besides the user's own.
var accounts = cliaccount.Store{Dir: "claude-code", ErrDefault: ErrDefaultAccount, ErrInvalidName: ErrInvalidAccountName, ErrNameTaken: ErrAccountNameTaken}

type signOutError struct{ error }

func (e signOutError) Is(target error) bool { return target == ErrSignOutFailed }
func (e signOutError) Unwrap() error        { return e.error }

func AccountName(name string) string { return cliaccount.Name(name) }

func accountDirectory(name string) (string, error) { return accounts.Directory(name) }

func CreateAccountConfig(ctx context.Context, name string) (Config, error) {
	if AccountName(name) != "default" {
		if err := accounts.Create(ctx, name); err != nil {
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

// SameProfile reports whether two account names open one profile.
func SameProfile(a, b string) bool { return accounts.Same(a, b) }

func Accounts() ([]string, error) { return accounts.Names() }

// RemoveAccount signs a PW profile out with the official CLI, then deletes it unless free reports it went into use meanwhile.
func RemoveAccount(ctx context.Context, name string, policy Policy, free func() error) error {
	if AccountName(name) == "default" {
		return ErrDefaultAccount
	}
	dir, err := accountDirectory(name)
	if err != nil {
		return err
	}
	release, err := accounts.LockProfile(ctx, name)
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
	// InEach also gives a path it can't check, as in a folder this user can't enter.
	matches := slices.DeleteFunc(fspath.InEach(filepath.Join(dir, "projects"), id+".jsonl"), func(path string) bool {
		_, err := os.Lstat(path)
		return err != nil
	})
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
