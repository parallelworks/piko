package antigravity

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/piko/internal/cliaccount"
	"github.com/parallelworks/piko/procgroup"
)

var (
	ErrDefaultAccount     = errors.New("default is your existing Antigravity login; sign out with `agy logout`")
	ErrInvalidAccountName = errors.New("account names must contain 1–64 letters, numbers, dots, @, hyphens or underscores, cannot be . or .., and cannot end in .lock")
	ErrAccountNameTaken   = errors.New("another Antigravity account already uses this name")
	ErrSignOutFailed      = errors.New("Antigravity did not sign the account out")
)

// accounts are the Antigravity logins piko keeps besides the user's own. A profile is the home folder agy signs in and reads usage with, as agy keeps one login per home.
var accounts = cliaccount.Store{Dir: "antigravity", ErrDefault: ErrDefaultAccount, ErrInvalidName: ErrInvalidAccountName, ErrNameTaken: ErrAccountNameTaken}

const (
	// fileLoginEnv keeps agy's login in a file under its folder. The system keyring holds one login for every home on the computer.
	fileLoginEnv = "AGY_CLI_FORCE_FILE_TOKEN_STORAGE"
	noUpdateEnv  = "AGY_CLI_DISABLE_AUTO_UPDATE"
	// loginFiles are the login's files in agy's folder.
	loginFiles = "antigravity-oauth-token*"
	loginFile  = "antigravity-oauth-token-unified"
)

// otherLogins sign agy in as something other than the account it was asked to run as.
var otherLogins = []string{"AGY_ADC_AUTH", "GEMINI_API_KEY"}

const accountCommandTimeout = 30 * time.Second

func AccountName(name string) string { return cliaccount.Name(name) }

func Accounts() ([]string, error) { return accounts.Names() }

// SameAccount reports whether two account names open one profile.
func SameAccount(a, b string) bool { return accounts.Same(a, b) }

func AccountDisplayNames(names []string) map[string]string { return accounts.DisplayNames(names) }

func RenameAccount(ctx context.Context, name, label string) error {
	return accounts.Rename(ctx, name, label)
}

// ForAccount is cfg running as the account name, the user's own login for default.
func (cfg Config) ForAccount(name string) (Config, error) {
	cfg.accountHome = ""
	if AccountName(name) == cliaccount.Default {
		return cfg, nil
	}
	dir, err := accounts.Directory(name)
	if err != nil {
		return cfg, err
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, fmt.Errorf("Antigravity account %q is not on this computer; select another account: %w", name, err)
	}
	if err != nil {
		return cfg, fmt.Errorf("Antigravity account %q is unavailable: %w", name, err)
	}
	if !info.IsDir() {
		return cfg, fmt.Errorf("Antigravity account %q must be a local directory", name)
	}
	cfg.accountHome = dir
	return cfg, nil
}

// environment is what agy runs with: the account's home and none of the variables that would sign it in as another.
func (cfg Config) environment() []string {
	env := cfg.Env
	if env == nil {
		env = os.Environ()
	}
	if cfg.accountHome == "" {
		return env
	}
	replaced := append([]string{"HOME", "USERPROFILE", fileLoginEnv, noUpdateEnv}, otherLogins...)
	env = slices.DeleteFunc(slices.Clone(env), func(value string) bool {
		key, _, _ := strings.Cut(value, "=")
		return slices.ContainsFunc(replaced, func(name string) bool { return strings.EqualFold(name, key) })
	})
	return append(env, "HOME="+cfg.accountHome, "USERPROFILE="+cfg.accountHome, fileLoginEnv+"=1", noUpdateEnv+"=true")
}

// loginDir is where agy keeps the account's login when it keeps it in files.
func (cfg Config) loginDir() (string, error) {
	home := cfg.accountHome
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return "", err
		}
	}
	return filepath.Join(home, ".gemini", "antigravity-cli"), nil
}

// takeLogin gives a session's folder the account's login files, which agy reads from there rather than from the account's home. The user's own login has none while the system keyring holds it.
func (h Home) takeLogin(cfg Config) error {
	if err := h.dropLogin(); err != nil {
		return err
	}
	dir, err := cfg.loginDir()
	if err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(dir, loginFiles))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(h.cliDir(), 0o700); err != nil {
		return err
	}
	for _, file := range files {
		if err := shareFile(file, filepath.Join(h.cliDir(), filepath.Base(file))); err != nil {
			return err
		}
	}
	return nil
}

// dropLogin removes the login from the session's folder. Refreshing it, agy replaces the link with a copy of its own, which would outlive the account.
func (h Home) dropLogin() error {
	files, err := filepath.Glob(filepath.Join(h.cliDir(), loginFiles))
	if err != nil {
		return err
	}
	var errs []error
	for _, file := range files {
		errs = append(errs, ignoreMissing(os.Remove(file)))
	}
	return errors.Join(errs...)
}

// shareFile links to, or copies where links need a privilege, as on Windows.
func shareFile(from, to string) error {
	if os.Symlink(from, to) == nil {
		return nil
	}
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(target, source)
	return errors.Join(err, target.Close())
}

func (cfg Config) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, executable(cmp.Or(cfg.Binary, Binary)), args...)
	cmd.Env = cfg.environment()
	return cmd
}

// run is the output of one of agy's own subcommands and, when it failed, what it said.
func (cfg Config) run(ctx context.Context, args ...string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, accountCommandTimeout)
	defer cancel()
	cmd := cfg.command(ctx, args...)
	cmd.Dir, _ = os.UserHomeDir()
	var stdout bytes.Buffer
	stderr := &tail{limit: 8 << 10}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 2 * time.Second
	procgroup.Set(cmd)
	err := cmd.Run()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		err = ErrNotInstalled
	}
	return stdout.Bytes(), strings.TrimSpace(stdout.String() + "\n" + stderr.String()), err
}

var signedInAs = regexp.MustCompile(`(?m)^Signed in as ([^\s()]+@[^\s()]+)`)

// SignedIn is the email the account is signed in with, "" when agy doesn't say, or ErrSignInRequired.
func SignedIn(ctx context.Context, cfg Config) (string, error) {
	_, said, err := cfg.run(ctx, "login", "--status")
	if err != nil {
		if _, exited := errors.AsType[*exec.ExitError](err); exited && strings.Contains(strings.ToLower(said), "not signed in") {
			return "", ErrSignInRequired
		}
		return "", fmt.Errorf("check the Antigravity sign-in: %w", err)
	}
	if match := signedInAs.FindStringSubmatch(said); match != nil {
		return strings.TrimSuffix(match[1], "."), nil
	}
	return "", nil
}

// Plan is the plan agy recorded with the account's login, "" while the system keyring holds the login.
func Plan(cfg Config) string {
	dir, err := cfg.loginDir()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dir, loginFile))
	if err != nil {
		return ""
	}
	var login struct {
		Plan string `json:"tier_display_name"`
	}
	_ = json.Unmarshal(data, &login)
	return login.Plan
}

// Limit is one of an account's usage limits, which the models of Group share.
type Limit struct {
	ID    string
	Group string
	// Window is how agy names the limit's length: 5h or weekly.
	Window string
	// UsedPercent is nil when agy doesn't say how much is left.
	UsedPercent *float64
	ResetsAt    *time.Time
}

// Usage reads the account's limits, which costs no quota.
func Usage(ctx context.Context, cfg Config) ([]Limit, error) {
	out, said, err := cfg.run(ctx, "usage", "--json")
	if err != nil {
		if _, exited := errors.AsType[*exec.ExitError](err); exited && strings.Contains(strings.ToLower(said), "sign in") {
			return nil, ErrSignInRequired
		}
		return nil, fmt.Errorf("read the Antigravity account's usage: %w", err)
	}
	return parseUsage(out)
}

func parseUsage(out []byte) ([]Limit, error) {
	var report struct {
		Command struct {
			Data struct {
				Groups []struct {
					Name    string `json:"name"`
					Buckets []struct {
						ID        string     `json:"id"`
						Window    string     `json:"window"`
						Remaining *float64   `json:"remaining_fraction"`
						ResetTime *time.Time `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal(out, &report); err != nil {
		return nil, fmt.Errorf("read the Antigravity account's usage: %w", err)
	}
	var limits []Limit
	for _, group := range report.Command.Data.Groups {
		for _, bucket := range group.Buckets {
			limit := Limit{ID: bucket.ID, Group: group.Name, Window: bucket.Window, ResetsAt: bucket.ResetTime}
			if bucket.Remaining != nil {
				limit.UsedPercent = new(100 * (1 - min(max(*bucket.Remaining, 0), 1)))
			}
			limits = append(limits, limit)
		}
	}
	return limits, nil
}

// LoginCommand signs the account in, creating its profile first. A sign-in off this computer has no browser here to open, so it takes a code instead.
func LoginCommand(ctx context.Context, name string, browser bool) (*exec.Cmd, Config, error) {
	if err := Installed(""); err != nil {
		return nil, Config{}, err
	}
	if AccountName(name) != cliaccount.Default {
		if err := accounts.Create(ctx, name); err != nil {
			return nil, Config{}, err
		}
	}
	cfg, err := Config{}.ForAccount(name)
	if err != nil {
		return nil, Config{}, err
	}
	args := []string{"login"}
	if !browser {
		args = append(args, "--no-browser")
	}
	return cfg.command(ctx, args...), cfg, nil
}

// RemoveAccount signs a profile out with agy, then deletes it unless free reports it went into use meanwhile.
func RemoveAccount(ctx context.Context, name string, free func() error) error {
	dir, err := accounts.Directory(name)
	if err != nil {
		return err
	}
	release, err := accounts.LockProfile(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	cfg, err := Config{}.ForAccount(name)
	if err != nil {
		return err
	}
	_, _, logoutErr := cfg.run(ctx, "logout")
	if _, err := SignedIn(ctx, cfg); !errors.Is(err, ErrSignInRequired) {
		if cause := errors.Join(logoutErr, err); cause != nil {
			return signOutError{fmt.Errorf("Antigravity account %q was not removed because signing out failed: %w", name, cause)}
		}
		return signOutError{fmt.Errorf("Antigravity account %q is still signed in after `agy logout`, so it was not removed", name)}
	}
	if err := free(); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

type signOutError struct{ error }

func (e signOutError) Is(target error) bool { return target == ErrSignOutFailed }
func (e signOutError) Unwrap() error        { return e.error }
