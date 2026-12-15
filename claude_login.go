package piko

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/claudecode"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
)

const claudeLoginLifetime = 10 * time.Minute

var (
	errClaudeLoginNotFound = problems.ClaudeLoginUnavailable.New("Claude Code sign-in is no longer available")
	errClaudeLoginLimit    = problems.ClaudeLoginLimit.New("too many Claude Code sign-ins are running")
	errClaudeLoginScope    = problems.ClaudeLoginScope.New("Claude Code sign-in is already running in another context")
)

type claudeLoginRecord struct {
	mu       sync.Mutex
	info     serverapi.ClaudeLogin
	actor    string
	subject  string
	session  string
	terminal *claudecode.LoginTerminal
	cancel   context.CancelFunc
	exited   func()
	done     chan struct{}
	changed  chan struct{}
}

func (r *claudeLoginRecord) snapshot(after int64) (serverapi.ClaudeLoginEvent, <-chan struct{}, <-chan struct{}) {
	state, terminalChanged := r.terminal.Snapshot(after)
	r.mu.Lock()
	defer r.mu.Unlock()
	return serverapi.ClaudeLoginEvent{Login: r.info, Data: state.Data, Offset: state.Offset, Next: state.Next}, terminalChanged, r.changed
}

func (r *claudeLoginRecord) update(status string, exitCode int, email string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.info.Status, r.info.ExitCode, r.info.Email = status, exitCode, email
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *claudeLoginRecord) complete(ctx context.Context, cfg claudecode.Config) {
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
		status, err := claudecode.SubscriptionStatus(ctx, cfg)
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
		r.update("signed_in", 0, status.Email)
	}
}

func (r *claudeLoginRecord) stop() {
	r.cancel()
	_ = r.terminal.Close()
	<-r.done
}

func (r *claudeLoginRecord) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

type claudeLoginService struct {
	mu        sync.Mutex
	ctx       context.Context
	authorize func(context.Context, string, string) (string, error)
	policy    claudecode.Policy
	exited    func(account string)
	logins    map[string]*claudeLoginRecord
	closed    bool
}

func newClaudeLoginService(ctx context.Context, authorize func(context.Context, string, string) (string, error), policy claudecode.Policy, exited func(account string)) *claudeLoginService {
	return &claudeLoginService{ctx: ctx, authorize: authorize, policy: policy, exited: exited, logins: map[string]*claudeLoginRecord{}}
}

func (s *claudeLoginService) start(ctx context.Context, session, actor, account string, columns, rows uint16) (*claudeLoginRecord, error) {
	subject, err := s.authorize(ctx, session, actor)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	account = claudecode.AccountName(account)
	if !claudecode.LoginTerminalSupported() {
		return nil, problems.ClaudeLoginUnsupported.New("Claude Code sign-in terminals are not supported on this host yet")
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
				return nil, errClaudeLoginLimit
			}
			continue
		}
		if login.info.Account == account {
			if login.actor != actor || login.subject != subject || login.session != session {
				return nil, errClaudeLoginScope
			}
			return login, nil
		}
	}
	if active >= 4 {
		return nil, errClaudeLoginLimit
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
	ctx, cancel := context.WithTimeout(s.ctx, claudeLoginLifetime)
	expiresAt, _ := ctx.Deadline()
	terminal, err := claudecode.StartLoginTerminal(ctx, account, s.policy, columns, rows)
	if err != nil {
		cancel()
		return nil, err
	}
	login := &claudeLoginRecord{
		info:  serverapi.ClaudeLogin{Id: randomHex(16), Account: account, Status: "running", ExpiresAt: expiresAt},
		actor: actor, subject: subject, session: session, terminal: terminal, cancel: cancel,
		exited: func() { s.exited(account) },
		done:   make(chan struct{}), changed: make(chan struct{}),
	}
	s.logins[login.info.Id] = login
	go login.complete(ctx, terminal.Config())
	return login, nil
}

func (s *claudeLoginService) signingIn(account string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, login := range s.logins {
		if sameClaudeAccount(login.info.Account, account) && !login.finished() {
			return true
		}
	}
	return false
}

// running reports a sign-in still in progress here.
func (s *claudeLoginService) running() bool {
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

func (s *claudeLoginService) find(id, actor string) (*claudeLoginRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	login := s.logins[id]
	if login == nil || (actor != "" && login.actor != actor) {
		return nil, errClaudeLoginNotFound
	}
	return login, nil
}

func (s *claudeLoginService) access(ctx context.Context, id, actor string) (*claudeLoginRecord, error) {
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
		return nil, problems.OwnerMismatch.New("this computer's pw signed in as a different user during Claude Code sign-in; sign in there as yourself with /auth, then start the sign-in again")
	}
	return login, nil
}

func (s *claudeLoginService) closeScope(session string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	var all []*claudeLoginRecord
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

func (s *appServer) startClaudeLogin(ctx context.Context, session, actor, account string, columns, rows uint16) (*claudeLoginRecord, error) {
	if session != "" {
		release := s.beginCreate(session)
		defer release()
	}
	release, err := claudeAccountUse.claim(account)
	if err != nil {
		return nil, err
	}
	defer release()
	return s.claudeLogins.start(ctx, session, actor, account, columns, rows)
}

func (s *claudeLoginService) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	all := make([]*claudeLoginRecord, 0, len(s.logins))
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

// refuseSignInChange refuses an answer read while this computer's pw signed in as someone other than subject.
func refuseSignInChange(subject, during string) error {
	if subject == currentPlatformSubject() {
		return nil
	}
	return problems.OwnerMismatch.New("this computer's pw signed in as a different user while " + during + "; sign in there as yourself with /auth, then try again")
}

func (s *appServer) authorizeClaudeAccounts(ctx context.Context, session, actor string) (string, error) {
	subject := currentPlatformSubject()
	if actor != "" && subject == "" {
		return "", problems.OwnerMismatch.New("this computer's pw is not signed in; sign in there as yourself with /auth before managing its Claude Code accounts from the web")
	}
	client := s.client
	if s.newClient != nil {
		resolved, err := s.newClient()
		if err != nil {
			return "", err
		}
		client = resolved
	}
	if err := requireClaudeCode(ctx, client); err != nil {
		return "", err
	}
	if err := refuseSignInChange(subject, "its Claude Code policy was checked"); err != nil {
		return "", err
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
