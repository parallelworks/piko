package antigravity_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/internal/fakeagy"
)

// accountFixture puts the fake agy on the PATH and gives the test a home of its own, returning its profiles' folder.
func accountFixture(t *testing.T) string {
	t.Helper()
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv(fakeAgyEnv, "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	name := "agy"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if os.Symlink(executable, filepath.Join(bin, name)) != nil {
		data, err := os.ReadFile(executable)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), data, 0o700))
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return filepath.Join(home, ".config", "pw", "antigravity", "accounts")
}

func addAccount(t *testing.T, root, name, email string) antigravity.Config {
	t.Helper()
	require.NoError(t, fakeagy.SignIn(filepath.Join(root, name), email))
	cfg, err := antigravity.Config{}.ForAccount(name)
	require.NoError(t, err)
	return cfg
}

func startAs(t *testing.T, cfg antigravity.Config) (*antigravity.Process, antigravity.Home) {
	t.Helper()
	cfg.Home = antigravity.Home(filepath.Join(t.TempDir(), "session"))
	require.NoError(t, cfg.Home.Prepare("", nil))
	p, err := antigravity.Start(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(p.Shutdown)
	return p, cfg.Home
}

func logins(t *testing.T, home antigravity.Home) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(string(home), "antigravity-cli", "antigravity-oauth-token*"))
	require.NoError(t, err)
	return files
}

func TestSessionsRunAsTheirAccounts(t *testing.T) {
	root := accountFixture(t)
	log := filepath.Join(t.TempDir(), "log.jsonl")
	t.Setenv(fakeagy.LogEnv, log)
	work, home := addAccount(t, root, "work", "work@example.com"), addAccount(t, root, "home", "home@example.com")
	plans := map[string]string{}
	for name, cfg := range map[string]antigravity.Config{"default": {}, "work": work, "home": home} {
		p, _ := startAs(t, cfg)
		session, err := p.New(t.Context())
		require.NoError(t, err, name)
		plans[name] = session.Plan
	}
	require.Equal(t, map[string]string{"default": fakeagy.OwnPlan, "work": fakeagy.AccountPlan, "home": fakeagy.AccountPlan}, plans)
	entries, err := fakeagy.ReadLog(log)
	require.NoError(t, err)
	var accounts []string
	for _, entry := range entries {
		if entry.Method == "session/new" {
			accounts = append(accounts, entry.Account)
		}
	}
	require.ElementsMatch(t, []string{fakeagy.OwnEmail, "work@example.com", "home@example.com"}, accounts)
}

// A signed-out account must never fall back to the user's own login, whose quota the turn would then use.
func TestASignedOutAccountDoesNotRunAsTheUsersOwnLogin(t *testing.T) {
	root := accountFixture(t)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "work"), 0o700))
	cfg, err := antigravity.Config{}.ForAccount("work")
	require.NoError(t, err)
	p, _ := startAs(t, cfg)
	_, err = p.New(t.Context())
	require.ErrorIs(t, err, antigravity.ErrSignInRequired)
	_, err = antigravity.SignedIn(t.Context(), cfg)
	require.ErrorIs(t, err, antigravity.ErrSignInRequired)
	_, err = antigravity.Usage(t.Context(), cfg)
	require.ErrorIs(t, err, antigravity.ErrSignInRequired)
}

func TestTheSessionFolderKeepsNoLoginOnceAgyStops(t *testing.T) {
	root := accountFixture(t)
	cfg := addAccount(t, root, "work", "work@example.com")
	p, home := startAs(t, cfg)
	held := logins(t, home)
	require.Len(t, held, 1)
	// agy replaces the link with a file of its own when it refreshes the login.
	require.NoError(t, os.Remove(held[0]))
	require.NoError(t, os.WriteFile(held[0], []byte("refreshed"), 0o600))
	p.Shutdown()
	require.Empty(t, logins(t, home))
	email, err := antigravity.SignedIn(t.Context(), cfg)
	require.NoError(t, err)
	require.Equal(t, "work@example.com", email)
}

func TestStartReplacesALoginAnEarlierAgyLeft(t *testing.T) {
	root := accountFixture(t)
	cfg := addAccount(t, root, "work", "work@example.com")
	cfg.Home = antigravity.Home(filepath.Join(t.TempDir(), "session"))
	require.NoError(t, cfg.Home.Prepare("", nil))
	left := filepath.Join(string(cfg.Home), "antigravity-cli", "antigravity-oauth-token-unified")
	require.NoError(t, os.WriteFile(left, []byte(`{"id_token_email":"other@example.com"}`), 0o600))
	log := filepath.Join(t.TempDir(), "log.jsonl")
	t.Setenv(fakeagy.LogEnv, log)
	p, err := antigravity.Start(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(p.Shutdown)
	_, err = p.New(t.Context())
	require.NoError(t, err)
	entries, err := fakeagy.ReadLog(log)
	require.NoError(t, err)
	require.Equal(t, "work@example.com", entries[len(entries)-1].Account)
}

func TestAnAccountIgnoresOtherSignIns(t *testing.T) {
	root := accountFixture(t)
	t.Setenv("GEMINI_API_KEY", "fixture-key")
	t.Setenv("GOOGLE_API_KEY", "fixture-key")
	t.Setenv("AGY_ADC_AUTH", "1")
	addAccount(t, root, "work", "work@example.com")
	cmd, _, err := antigravity.LoginCommand(t.Context(), "work", true)
	require.NoError(t, err)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		assert.Equal(t, []string{"login"}, cmd.Args[1:])
	} else {
		assert.Equal(t, []string{"login", "--no-browser"}, cmd.Args[1:], "a browser would open on a blank profile in the account's folder")
	}
	assert.Contains(t, cmd.Env, "HOME="+filepath.Join(root, "work"))
	assert.Contains(t, cmd.Env, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
	assert.False(t, slices.ContainsFunc(cmd.Env, func(value string) bool {
		return strings.HasPrefix(value, "GEMINI_API_KEY=") || strings.HasPrefix(value, "GOOGLE_API_KEY=") || strings.HasPrefix(value, "AGY_ADC_AUTH=")
	}))
	own, _, err := antigravity.LoginCommand(t.Context(), "default", false)
	require.NoError(t, err)
	assert.Equal(t, []string{"login", "--no-browser"}, own.Args[1:])
	assert.Contains(t, own.Env, "GEMINI_API_KEY=fixture-key")
	assert.Contains(t, own.Env, "HOME="+os.Getenv("HOME"))
}

func TestAccountUsage(t *testing.T) {
	root := accountFixture(t)
	cfg := addAccount(t, root, "work", "work@example.com")
	limits, err := antigravity.Usage(t.Context(), cfg)
	require.NoError(t, err)
	reset := time.Date(2099, 1, 2, 3, 4, 5, 0, time.UTC)
	require.Equal(t, []antigravity.Limit{
		{ID: "gemini-weekly", Group: "Gemini Models", Window: "weekly", UsedPercent: new(25.0), ResetsAt: &reset},
		{ID: "gemini-5h", Group: "Gemini Models", Window: "5h", UsedPercent: new(0.0)},
		{ID: "3p-weekly", Group: "Claude and GPT models", Window: "weekly", ResetsAt: &reset},
	}, limits)
	require.Equal(t, fakeagy.AccountPlan, antigravity.Plan(cfg))
	require.Empty(t, antigravity.Plan(antigravity.Config{}))
	email, err := antigravity.SignedIn(t.Context(), antigravity.Config{})
	require.NoError(t, err)
	require.Equal(t, fakeagy.OwnEmail, email)
}

func TestRemoveAccount(t *testing.T) {
	root := accountFixture(t)
	free := func() error { return nil }
	addAccount(t, root, "work", "work@example.com")
	require.ErrorIs(t, antigravity.RemoveAccount(t.Context(), "default", free), antigravity.ErrDefaultAccount)
	require.ErrorIs(t, antigravity.RemoveAccount(t.Context(), "../work", free), antigravity.ErrInvalidAccountName)
	require.ErrorIs(t, antigravity.RemoveAccount(t.Context(), "missing", free), fs.ErrNotExist)

	t.Setenv(fakeagy.StuckLogoutEnv, "1")
	require.ErrorIs(t, antigravity.RemoveAccount(t.Context(), "work", free), antigravity.ErrSignOutFailed)
	require.DirExists(t, filepath.Join(root, "work"))
	t.Setenv(fakeagy.StuckLogoutEnv, "")

	require.ErrorIs(t, antigravity.RemoveAccount(t.Context(), "work", func() error { return fs.ErrExist }), fs.ErrExist)
	require.DirExists(t, filepath.Join(root, "work"))
	require.NoError(t, antigravity.RemoveAccount(t.Context(), "work", free))
	require.NoDirExists(t, filepath.Join(root, "work"))
	names, err := antigravity.Accounts()
	require.NoError(t, err)
	require.Equal(t, []string{"default"}, names)
}

func TestAnotherSpellingOfAnAccountsNameIsRefused(t *testing.T) {
	root := accountFixture(t)
	addAccount(t, root, "work", "work@example.com")
	for _, name := range []string{"Default", "default."} {
		_, _, err := antigravity.LoginCommand(t.Context(), name, false)
		require.ErrorIs(t, err, antigravity.ErrAccountNameTaken, name)
		require.NoDirExists(t, filepath.Join(root, name))
	}
	_, cfg, err := antigravity.LoginCommand(t.Context(), "WORK", false)
	if _, statErr := os.Stat(filepath.Join(root, "WORK")); statErr == nil {
		require.NoError(t, err)
		email, err := antigravity.SignedIn(t.Context(), cfg)
		require.NoError(t, err)
		require.Equal(t, "work@example.com", email, "the disk ignores case, so the name opens the account itself")
		return
	}
	require.ErrorIs(t, err, antigravity.ErrAccountNameTaken)
}

func TestSweepLoginsRemovesOnlyWhatNoAgyUses(t *testing.T) {
	root := accountFixture(t)
	state := filepath.Join(t.TempDir(), "with [brackets]", "antigravity")
	cfg := addAccount(t, root, "work", "work@example.com")
	cfg.Home = antigravity.Home(filepath.Join(state, "sessions", "live"))
	require.NoError(t, cfg.Home.Prepare("", nil))
	p, err := antigravity.Start(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(p.Shutdown)
	var left []string
	for _, folder := range []string{"sessions/dead", "sessions/live/subagents/task-1", "scratch/complete-1", "session-2"} {
		dir := filepath.Join(state, filepath.FromSlash(folder), "antigravity-cli")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		left = append(left, filepath.Join(dir, "antigravity-oauth-token-unified"))
		require.NoError(t, os.WriteFile(left[len(left)-1], []byte("refreshed"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{}"), 0o600))
	}
	elsewhere := filepath.Join(state, "sessions", "elsewhere")
	kept := filepath.Join(elsewhere, "antigravity-cli", "antigravity-oauth-token-unified")
	require.NoError(t, os.MkdirAll(filepath.Dir(kept), 0o700))
	require.NoError(t, os.WriteFile(kept, []byte("in use"), 0o600))
	require.NoError(t, antigravity.SweepLogins(t.Context(), state, func(dir string) bool { return dir == elsewhere }))
	require.FileExists(t, kept)
	for _, path := range left {
		require.NoFileExists(t, path)
		require.FileExists(t, filepath.Join(filepath.Dir(path), "settings.json"))
	}
	live := filepath.Join(string(cfg.Home), "antigravity-cli", "antigravity-oauth-token-unified")
	require.FileExists(t, live, "the sweep took the login of an agy still running")
	p.Shutdown()
	require.NoFileExists(t, live)
	require.NoError(t, antigravity.SweepLogins(t.Context(), filepath.Join(state, "missing"), func(string) bool { return false }))
}

// lateContext runs meanwhile as a limit is set on it, before the limited work starts.
type lateContext struct {
	context.Context
	meanwhile func()
}

func (c lateContext) Deadline() (time.Time, bool) {
	c.meanwhile()
	return c.Context.Deadline()
}

// On a slow computer, a sweep can take longer to get to a folder's lock than it waits for one that's held.
func TestSweepLoginsPassesOverOnlyAHeldLock(t *testing.T) {
	accountFixture(t)
	const wait = 100 * time.Millisecond
	for name, tc := range map[string]struct {
		// slow is how long lockLogin takes to first try the lock, and taken has another take it by then.
		slow  time.Duration
		taken bool
		// heldFor is how long another holds the lock from when the sweep starts.
		heldFor time.Duration
		// refused makes a lock file the lock helper refuses, so nothing tells whether the lock is held.
		refused func(path string) error
		left    bool
	}{
		"free, tried late":          {slow: 10 * wait},
		"let go of while it waits":  {heldFor: wait / 2},
		"held":                      {heldFor: time.Hour, left: true},
		"taken once it looked free": {taken: true, left: true},
		"a link":                    {refused: func(path string) error { return os.Symlink(path+"-elsewhere", path) }, left: true},
		"not to be opened":          {refused: func(path string) error { return os.WriteFile(path, nil, 0) }, left: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root := t.TempDir()
				folder := filepath.Join(root, "session")
				login := filepath.Join(folder, "antigravity-cli", "antigravity-oauth-token-unified")
				require.NoError(t, os.MkdirAll(filepath.Dir(login), 0o700))
				require.NoError(t, os.WriteFile(login, []byte("refreshed"), 0o600))
				// As an agy's process holds it.
				hold := func(d time.Duration) {
					unlock, err := appdirs.AcquireFileLock(filepath.Join(folder, "login"))
					require.NoError(t, err)
					timer := time.AfterFunc(d, unlock)
					t.Cleanup(func() { timer.Stop(); unlock() })
				}
				if tc.refused != nil {
					if runtime.GOOS == "windows" || os.Geteuid() == 0 {
						t.Skip("needs a system and a user that can be refused a file")
					}
					require.NoError(t, tc.refused(filepath.Join(folder, "login.lock")))
				}
				if tc.heldFor > 0 {
					hold(tc.heldFor)
				}
				ctx := lateContext{t.Context(), func() {
					<-time.After(tc.slow)
					if tc.taken {
						hold(time.Hour)
					}
				}}
				start := time.Now()
				require.NoError(t, antigravity.SweepLogins(ctx, root, func(string) bool { return false }))
				if tc.heldFor > wait {
					require.Equal(t, wait, time.Since(start), "how long the sweep waited for the lock")
				}
				if tc.left {
					require.FileExists(t, login, "the sweep took a login without its lock")
				} else {
					require.NoFileExists(t, login, "the sweep passed over a lock nobody holds")
				}
			})
		})
	}
}

func TestALoginIsFoundUnderAFolderWithGlobCharacters(t *testing.T) {
	accountFixture(t)
	config := filepath.Join(t.TempDir(), "config [1]")
	t.Setenv("XDG_CONFIG_HOME", config)
	cfg := addAccount(t, filepath.Join(config, "pw", "antigravity", "accounts"), "work", "work@example.com")
	p, home := startAs(t, cfg)
	require.FileExists(t, filepath.Join(string(home), "antigravity-cli", "antigravity-oauth-token-unified"))
	_, err := p.New(t.Context())
	require.NoError(t, err)
}
