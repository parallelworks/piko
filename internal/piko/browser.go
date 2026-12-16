package piko

import (
	"crypto/rand"
	"errors"
	"path/filepath"
	"slices"
	"sync"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/chrome"
	"github.com/parallelworks/piko/permissions"
	"github.com/parallelworks/piko/serverapi"
)

// browserService links the daemon to the browser extension. Every session with the browser tools shares it.
type browserService struct {
	client *chrome.Client
	// register makes this computer's browsers start this piko's helper when the extension connects. It runs at the
	// first session that turns the tools on, so the extension can connect before the first call, and at each call
	// until it works.
	register func() error
	// follow starts keeping the extension's view of the sessions current, once for each daemon.
	follow func()
}

func newBrowserService(s *appServer) *browserService {
	return &browserService{
		client:   chrome.NewClient(browserHelperDirs(), hostKey(), s.stopFromBrowser),
		register: untilSuccess(registerBrowserHelper),
		follow:   sync.OnceFunc(func() { go s.followBrowserSessions() }),
	}
}

// untilSuccess runs f at each call until it succeeds once, so a failure the user fixes needs no daemon restart.
func untilSuccess(f func() error) func() error {
	var mu sync.Mutex
	done := false
	return func() error {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return nil
		}
		err := f()
		done = err == nil
		return err
	}
}

// browserHelperDirs are where helpers keep their sockets: this piko's, and the other build's, standalone or embedded,
// since the browser starts whichever registered last.
func browserHelperDirs() []string {
	var dirs []string
	if dir, err := appdirs.StatePath("chrome"); err == nil {
		dirs = append(dirs, dir)
	}
	if root, err := appdirs.OtherStatePath(); err == nil {
		dirs = append(dirs, filepath.Join(root, "chrome"))
	}
	return dirs
}

// registerBrowserHelper names the helper's folder on its command line: the browser starts the helper in its own
// environment, which lacks an XDG_STATE_HOME set in a shell profile. The folder stays under the state folder, where
// the shell sandbox keeps commands away from the socket.
func registerBrowserHelper() error {
	dir, err := appdirs.StatePath("chrome")
	if err != nil {
		return err
	}
	executable, err := host.Current().Executable()
	if err != nil {
		return err
	}
	command := append([]string{executable}, host.Current().Args("chrome-host")...)
	return chrome.Register(dir, append(command, "--dir", dir))
}

// browserSession gives a session with the browser tools its own use of the daemon's browser, and starts the helper's
// registration.
func (s *appServer) browserSession(on bool) *browserSession {
	if !on {
		return nil
	}
	go func() { _ = s.browser.register() }()
	s.browser.follow()
	return &browserSession{service: s.browser}
}

// stopFromBrowser stops the turn of a session whose stop the user pressed in the browser.
func (s *appServer) stopFromBrowser(id string) {
	if ls := s.get(id); ls != nil {
		_ = ls.stop(false)
	}
}

// followBrowserSessions sends the extension each change to a session it shows, as the session list hears of it.
func (s *appServer) followBrowserSessions() {
	sub, unsubscribe := s.lists.subscribe(false, false)
	defer unsubscribe()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-sub.gone:
			return
		case <-sub.wake:
		}
		for _, id := range sub.take() {
			ls := s.get(id)
			if ls == nil || ls.agent.browser == nil {
				continue
			}
			if session, err := ls.agent.browserDescription(ls.browserState()); err == nil {
				_ = s.browser.client.Update(session)
			}
		}
	}
}

// browserState is the session's state as the extension shows it.
func (ls *liveSession) browserState() chrome.SessionState {
	switch ls.status() {
	case serverapi.SessionStatusAwaitingApproval:
		return chrome.StateNeedsInput
	case serverapi.SessionStatusRunning:
		return chrome.StateWorking
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.lastInterrupted || ls.lastError != "" {
		return chrome.StateStopped
	}
	return chrome.StateDone
}

var errBrowserRulesTooBroad = errors.New("piko refuses every browser call: a deny rule names sites by a pattern that the browser can't block, such as Browser(domain:*) or Browser(domain:example.*)")

// browserDescription is the session as the extension shows it: the root's, whose tab group its subagents share.
func (a *Agent) browserDescription(state chrome.SessionState) (chrome.Session, error) {
	root := a.subagentRoot()
	sites, ok := root.engine.BlockedSites()
	if !ok {
		return chrome.Session{}, errBrowserRulesTooBroad
	}
	name, autoName := root.sessionLabels()
	return chrome.Session{
		ID:           root.SessionId(),
		Name:         serverapi.SessionLabel(name, autoName, "piko"),
		State:        state,
		ChatURL:      remoteSessionURL(root),
		BlockedSites: sites,
	}, nil
}

func (a *Agent) browserSubagent() bool { return a.parentRoot != nil }

// browserSession is a root session's use of the browser, which its subagents share. What it knows belongs to one
// session ID, so /clear, which gives the session a new one, starts with no tabs and no grants.
type browserSession struct {
	service *browserService

	mu sync.Mutex
	id string
	// tabs is the site each tab was on at its last call, the only record of which site a tab is on.
	tabs   map[int]string
	grants map[string]permissions.SiteGrant
	// shots are the session's last screenshots, which BrowserUpload names by ID.
	shots []browserShot
}

// browserShot is a screenshot that piko returned, and the site that it shows.
type browserShot struct {
	id   string
	site string
	data []byte
}

// keptShots is how many of a session's screenshots piko keeps for BrowserUpload.
const keptShots = 5

// forLocked drops what the session knew when the root session's ID changed.
func (b *browserSession) forLocked(id string) {
	if b.id != id {
		b.id, b.tabs, b.grants = id, map[int]string{}, map[string]permissions.SiteGrant{}
		b.shots = nil
	}
}

// addShot keeps a screenshot of site, in place of the oldest that the session keeps, and returns its ID.
func (b *browserSession) addShot(id, site string, data []byte) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forLocked(id)
	// A random ID, unlike a count, never names a screenshot that piko took before it restarted.
	shot := browserShot{id: rand.Text()[:8], site: site, data: data}
	b.shots = append(b.shots, shot)
	if len(b.shots) > keptShots {
		b.shots = b.shots[1:]
	}
	return shot.id
}

func (b *browserSession) shot(id, shotID string) (browserShot, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forLocked(id)
	i := slices.IndexFunc(b.shots, func(s browserShot) bool { return s.id == shotID })
	if i < 0 {
		return browserShot{}, false
	}
	return b.shots[i], true
}

func (b *browserSession) tabSite(id string, tab int) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forLocked(id)
	site, ok := b.tabs[tab]
	return site, ok
}

func (b *browserSession) setTabSite(id string, tab int, site string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forLocked(id)
	if site == "" {
		delete(b.tabs, tab)
		return
	}
	b.tabs[tab] = site
}

func (b *browserSession) grant(id, site string) permissions.SiteGrant {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forLocked(id)
	return b.grants[site]
}

// raiseGrant never lowers a grant: a plain approval after "allow all" leaves all.
func (b *browserSession) raiseGrant(id, site string, level permissions.SiteGrant) {
	if site == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forLocked(id)
	b.grants[site] = max(b.grants[site], level)
}
