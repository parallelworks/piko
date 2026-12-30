package piko

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/cliaccount"
	"github.com/parallelworks/piko/internal/logincli"
	"github.com/parallelworks/piko/internal/textutil"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const loginLifetime = 10 * time.Minute

// loginCLI is a CLI whose accounts sign in from a terminal the daemon opens.
type loginCLI struct {
	product string
	// start runs the CLI's own sign-in for account, with the check of who it signed in, "" when the CLI doesn't say.
	start func(ctx context.Context, account string, columns, rows uint16) (*logincli.Terminal, func(context.Context) (email string, err error), error)

	errNotFound, errLimit, errScope, errUnsupported error
	// invalid and finished are the problems of a request the CLI's terminal can't take.
	invalid, finished *problem.Type
}

type loginRecord struct {
	mu       sync.Mutex
	info     serverapi.ClaudeLogin
	actor    string
	subject  string
	session  string
	terminal *logincli.Terminal
	cancel   context.CancelFunc
	exited   func()
	done     chan struct{}
	changed  chan struct{}
}

func (r *loginRecord) snapshot(after int64) (serverapi.ClaudeLoginEvent, <-chan struct{}, <-chan struct{}) {
	state, terminalChanged := r.terminal.Snapshot(after)
	r.mu.Lock()
	defer r.mu.Unlock()
	return serverapi.ClaudeLoginEvent{Login: r.info, Data: state.Data, Offset: state.Offset, Next: state.Next}, terminalChanged, r.changed
}

func (r *loginRecord) update(status string, exitCode int, email string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.info.Status, r.info.ExitCode, r.info.Email = status, exitCode, email
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *loginRecord) complete(ctx context.Context, signedIn func(context.Context) (string, error)) {
	defer close(r.done)
	defer r.cancel()
	<-r.terminal.Done()
	r.exited()
	state, _ := r.terminal.Snapshot(0)
	switch {
	case errors.Is(state.Err, context.DeadlineExceeded):
		r.update("expired", state.ExitCode, "")
	case errors.Is(state.Err, context.Canceled):
		r.update("canceled", state.ExitCode, "")
	case state.Err != nil || state.ExitCode != 0:
		r.update("failed", state.ExitCode, "")
	default:
		r.update("checking", 0, "")
		email, err := signedIn(ctx)
		if err != nil {
			switch {
			case errors.Is(ctx.Err(), context.DeadlineExceeded):
				r.update("expired", 0, "")
			case ctx.Err() != nil:
				r.update("canceled", 0, "")
			default:
				r.update("failed", 0, "")
			}
			return
		}
		r.update("signed_in", 0, email)
	}
}

func (r *loginRecord) stop() {
	r.cancel()
	_ = r.terminal.Close()
	<-r.done
}

func (r *loginRecord) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// loginService is one CLI's sign-ins on this computer.
type loginService struct {
	cli       loginCLI
	mu        sync.Mutex
	ctx       context.Context
	authorize func(context.Context, string, string) (string, error)
	// pause readies an account's login for a change, which is over at resume.
	pause  func(ctx context.Context, account string) (resume func(), err error)
	logins map[string]*loginRecord
	closed bool
}

func newLoginService(ctx context.Context, cli loginCLI, authorize func(context.Context, string, string) (string, error), pause func(context.Context, string) (func(), error)) *loginService {
	return &loginService{ctx: ctx, cli: cli, authorize: authorize, pause: pause, logins: map[string]*loginRecord{}}
}

func (s *loginService) start(ctx context.Context, session, actor, account string, columns, rows uint16) (*loginRecord, error) {
	subject, err := s.authorize(ctx, session, actor)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	account = cliaccount.Name(account)
	if !logincli.Supported() {
		return nil, s.cli.errUnsupported
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.closed {
		return nil, errSessionClosed
	}
	now, active := time.Now(), 0
	for id, login := range s.logins {
		if now.After(login.info.ExpiresAt) && login.finished() {
			delete(s.logins, id)
			continue
		}
		if login.finished() {
			continue
		}
		active++
		if now.After(login.info.ExpiresAt) {
			login.cancel()
			if login.info.Account == account {
				return nil, s.cli.errLimit
			}
			continue
		}
		if login.info.Account == account {
			if login.actor != actor || login.subject != subject || login.session != session {
				return nil, s.cli.errScope
			}
			return login, nil
		}
	}
	if active >= 4 {
		return nil, s.cli.errLimit
	}
	if len(s.logins) >= 16 {
		var oldest string
		for id, login := range s.logins {
			if login.finished() && (oldest == "" || login.info.ExpiresAt.Before(s.logins[oldest].info.ExpiresAt)) {
				oldest = id
			}
		}
		delete(s.logins, oldest)
	}
	resume, err := s.pause(ctx, account)
	if err != nil {
		return nil, err
	}
	request := ctx
	ctx, cancel := context.WithTimeout(s.ctx, loginLifetime)
	expiresAt, _ := ctx.Deadline()
	// A sign-in outlives the request that started it, but a request that ends sooner calls it off.
	stop := context.AfterFunc(request, cancel)
	terminal, signedIn, err := s.cli.start(ctx, account, columns, rows)
	if !stop() && err == nil {
		_ = terminal.Close()
		err = request.Err()
	}
	if err != nil {
		cancel()
		resume()
		return nil, s.startErr(err)
	}
	login := &loginRecord{
		info:  serverapi.ClaudeLogin{Id: textutil.RandomHex(16), Account: account, Status: "running", ExpiresAt: expiresAt},
		actor: actor, subject: subject, session: session, terminal: terminal, cancel: cancel,
		exited: resume,
		done:   make(chan struct{}), changed: make(chan struct{}),
	}
	s.logins[login.info.Id] = login
	go login.complete(ctx, signedIn)
	return login, nil
}

// startErr is what a client hears of a sign-in that could not start. Only a problem is worded for one: any other error can name a path on this computer, so it goes to the daemon's log.
func (s *loginService) startErr(err error) error {
	if _, known := errors.AsType[*problem.Problem](err); known {
		return err
	}
	// The request ended or the daemon stops, so nothing went wrong.
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	fmt.Fprintf(os.Stderr, "piko daemon: could not start a sign-in to %s: %v\n", s.cli.product, err)
	reason := " sign-in could not start; the piko daemon log has the details"
	if errors.Is(err, syscall.EPERM) {
		reason = " sign-in could not start: operation not permitted; try again, or see the piko daemon log for the details"
	}
	return problem.Status(http.StatusInternalServerError, s.cli.product+reason).WithCause(err)
}

func (s *loginService) signingIn(account string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, login := range s.logins {
		if sameAccount(login.info.Account, account) && !login.finished() {
			return true
		}
	}
	return false
}

// running reports a sign-in still in progress here.
func (s *loginService) running() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, login := range s.logins {
		if !login.finished() {
			return true
		}
	}
	return false
}

func (s *loginService) find(id, actor string) (*loginRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	login := s.logins[id]
	if login == nil || (actor != "" && login.actor != actor) {
		return nil, s.cli.errNotFound
	}
	return login, nil
}

func (s *loginService) access(ctx context.Context, id, actor string) (*loginRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	login, err := s.find(id, actor)
	if err != nil {
		return nil, err
	}
	subject, err := s.authorize(ctx, login.session, actor)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A policy check that could not reach the platform is not a refusal; stopping on it would end the sign-in mid-OAuth.
		if _, refused := errors.AsType[*problem.Problem](err); refused || errors.Is(err, errSessionClosed) {
			login.stop()
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if subject != login.subject {
		login.stop()
		return nil, problems.OwnerMismatch.New("this computer's pw signed in as a different user during " + s.cli.product + " sign-in; sign in there as yourself with /auth, then start the sign-in again")
	}
	return login, nil
}

func (s *loginService) closeScope(session string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	var all []*loginRecord
	for _, login := range s.logins {
		if login.session == session {
			all = append(all, login)
		}
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, login := range all {
		wg.Go(login.stop)
	}
	wg.Wait()
}

func (s *loginService) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	all := make([]*loginRecord, 0, len(s.logins))
	for _, login := range s.logins {
		all = append(all, login)
	}
	clear(s.logins)
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, login := range all {
		wg.Go(login.stop)
	}
	wg.Wait()
}

// loginServices are the sign-ins of every CLI the daemon opens terminals for.
func (s *appServer) loginServices() []*loginService {
	return []*loginService{s.claudeLogins, s.antigravityLogins}
}

func (s *appServer) signingIn() bool {
	return slices.ContainsFunc(s.loginServices(), (*loginService).running)
}

func (s *appServer) closeSessionLogins(session string) {
	for _, logins := range s.loginServices() {
		logins.closeScope(session)
	}
}

func (s *appServer) startLogin(ctx context.Context, logins *loginService, use *accountClaims, session, actor, account string, columns, rows uint16) (*loginRecord, error) {
	if session != "" {
		release := s.beginCreate(session)
		defer release()
	}
	release, err := use.claim(account)
	if err != nil {
		return nil, err
	}
	defer release()
	return logins.start(ctx, session, actor, account, columns, rows)
}

// authorizeAccounts is the platform user whose accounts of product a caller may manage: any for a local one, and the signed-in user's for a remote one the session, or the computer without one, lets in.
func (s *appServer) authorizeAccounts(ctx context.Context, session, actor, product string, require func(context.Context, *parallelworks.Client) error) (string, error) {
	subject := currentPlatformSubject()
	if actor != "" && subject == "" {
		return "", problems.OwnerMismatch.New("this computer's pw is not signed in; sign in there as yourself with /auth before managing its " + product + " accounts from the web")
	}
	client := s.client
	if s.newClient != nil {
		resolved, err := s.newClient()
		if err != nil {
			return "", err
		}
		client = resolved
	}
	if err := require(ctx, client); err != nil {
		return "", err
	}
	if subject != currentPlatformSubject() {
		return "", problems.OwnerMismatch.New("this computer's pw signed in as a different user while its " + product + " policy was checked; sign in there as yourself with /auth, then try again")
	}
	if session == "" {
		if actor != "" && !loadRemotePolicy().remoteStart {
			return "", mapSessionErr(errRemoteStartOff)
		}
	} else {
		ls, err := s.steeredSession(session, actor != "")
		if err != nil {
			return "", err
		}
		if actor != "" && !ls.agent.RemoteControl() {
			return "", mapSessionErr(errRemoteControlOff)
		}
		ls.mu.Lock()
		if ls.closed {
			ls.mu.Unlock()
			return "", errSessionClosed
		}
		ls.lastActive = time.Now()
		ls.mu.Unlock()
	}
	return subject, nil
}
