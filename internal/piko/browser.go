package piko

import (
	"sync"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/chrome"
)

// browserService links the daemon to the browser extension. Every session with the browser tools shares it.
type browserService struct {
	// register makes this computer's browsers start this piko's helper when the extension connects. It runs once for
	// each daemon, at the first session that turns the tools on, so the extension can connect before the first call.
	register func() error
}

func newBrowserService() *browserService {
	return &browserService{register: sync.OnceValue(registerBrowserHelper)}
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

// browserSession is a root session's use of the browser, which its subagents share.
type browserSession struct {
	service *browserService
}

// browserSession gives a session with the browser tools its own use of the daemon's browser, and starts the helper's
// registration.
func (s *appServer) browserSession(on bool) *browserSession {
	if !on {
		return nil
	}
	go func() { _ = s.browser.register() }()
	return &browserSession{service: s.browser}
}
