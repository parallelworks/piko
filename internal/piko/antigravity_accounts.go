package piko

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os/exec"
	"slices"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/internal/cliaccount"
	"github.com/parallelworks/piko/internal/logincli"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// antigravityAccountUse is process-wide, like the Antigravity profiles it guards.
var antigravityAccountUse = accountClaims{
	errRemoving: func(name string) error {
		return problems.AntigravityAccountRemoving.New("Antigravity account " + name + " is being removed from this computer")
	},
	errInUse: func(name string) error {
		return problems.AntigravityAccountInUse.New("a session or sign-in on this computer uses Antigravity account " + name)
	},
}

// antigravityReads is process-wide too.
var antigravityReads accountReads

// AntigravityAccount is the Antigravity login the session's Antigravity models run as, which its subagents share.
func (a *Agent) AntigravityAccount() string {
	if a.parentRoot != nil {
		return a.parentRoot.AntigravityAccount()
	}
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	return antigravity.AccountName(a.antigravityAccount)
}

func (a *Agent) setAntigravityAccount(name string) {
	a.modelMu.Lock()
	a.antigravityAccount = name
	a.modelMu.Unlock()
	a.leaveAntigravityAccount()
}

// nextAntigravityAccount is the Antigravity login the next turn runs as, counting one held for it.
func (a *Agent) nextAntigravityAccount() string {
	if held := a.heldTurnSettings(); held.AntigravityAccount != nil {
		return antigravity.AccountName(*held.AntigravityAccount)
	}
	return a.AntigravityAccount()
}

// prepareAntigravityAccount is why the account can't take over a session here now: Antigravity can't run, or the account is missing or signed out. It leaves the account's models listed.
func prepareAntigravityAccount(ctx context.Context, client *parallelworks.Client, name string) error {
	if err := requireAntigravity(ctx, client); err != nil {
		return err
	}
	cfg, err := antigravityConfig(name)
	if err != nil {
		return err
	}
	if _, err := antigravity.SignedIn(ctx, cfg); err != nil {
		return antigravitySignInErr(err)
	}
	_, err = antigravityModels.forAccount(name).load(ctx, false)
	return antigravitySignInErr(err)
}

// antigravityAccountSessions are the live sessions running Antigravity as name, after any switch held for their turn, that a caller may move off it.
func (s *appServer) antigravityAccountSessions(name string, remote bool) []*liveSession {
	return s.accountSessions(remote, func(a *Agent) bool {
		return sameAccount(a.nextAntigravityAccount(), name) && runsOnAntigravity(a.nextModel())
	})
}

func (s *appServer) antigravityAccountInUse(name string) bool {
	return s.antigravityLogins.signingIn(name) || len(s.accountSessions(false, func(a *Agent) bool {
		return sameAccount(a.AntigravityAccount(), name) || sameAccount(a.nextAntigravityAccount(), name)
	})) > 0
}

func (s *appServer) moveAntigravityAccountSessions(ctx context.Context, from, to, except string, remote bool) ([]string, error) {
	if sameAccount(from, to) {
		return []string{}, nil
	}
	return patchSessions(ctx, s.antigravityAccountSessions(from, remote), except, serverapi.SessionSettingsPatch{AntigravityAccount: &to}, remote)
}

func antigravityLoginCLI() loginCLI {
	return loginCLI{
		product:        "Antigravity",
		errNotFound:    problems.AntigravityLoginUnavailable.New("Antigravity sign-in is no longer available"),
		errLimit:       problems.AntigravityLoginLimit.New("too many Antigravity sign-ins are running"),
		errScope:       problems.AntigravityLoginScope.New("Antigravity sign-in is already running in another context"),
		errUnsupported: problems.AntigravityLoginUnsupported.New("Antigravity sign-in terminals are not supported on this host yet"),
		invalid:        problems.AntigravityLoginInvalid, finished: problems.AntigravityLoginFinished,
		start: func(ctx context.Context, account string, columns, rows uint16) (*logincli.Terminal, func(context.Context) (string, error), error) {
			var cfg antigravity.Config
			terminal, err := logincli.Start(ctx, columns, rows, func(ctx context.Context) (*exec.Cmd, error) {
				// Whoever signs in from the daemon's terminal may be at another computer, where a browser opened here is no use.
				cmd, started, err := antigravity.LoginCommand(ctx, account, false)
				cfg = started
				// Not for the terminal's own errors, where a missing file says nothing of the account.
				return cmd, antigravityAccountErr(account, err)
			})
			if err != nil {
				return nil, nil, err
			}
			return terminal, func(ctx context.Context) (string, error) { return antigravity.SignedIn(ctx, cfg) }, nil
		},
	}
}

// accountSignIns counts the sign-ins each account has been through, so a process started before the last one is known to run on an earlier login.
type accountSignIns struct {
	mu     sync.Mutex
	counts map[string]int
}

// antigravitySignIns is process-wide, like the Antigravity profiles.
var antigravitySignIns accountSignIns

func (s *accountSignIns) add(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counts == nil {
		s.counts = map[string]int{}
	}
	s.counts[cliaccount.Key(name)]++
}

func (s *accountSignIns) count(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[cliaccount.Key(name)]
}

// antigravitySignedIn drops what was read of the account before its sign-in ended, which may be another login's, and has each agy running as it start over with the new login.
func (s *appServer) antigravitySignedIn(account string) {
	antigravitySignIns.add(account)
	s.antigravityUsage.rows.Forget(account)
	antigravityModels.forget(account)
}

// pauseAntigravityAccount keeps reads of the account from running while it signs in. What signed in counts from the start as well, as a terminal goes on from its own sign-in without waiting for the end to be seen here.
func (s *appServer) pauseAntigravityAccount(ctx context.Context, account string) (func(), error) {
	resume, err := antigravityReads.stop(ctx, account)
	if err != nil {
		return nil, err
	}
	s.antigravitySignedIn(account)
	return func() {
		resume()
		s.antigravitySignedIn(account)
	}, nil
}

func (s *appServer) authorizeAntigravityAccounts(ctx context.Context, session, actor string) (string, error) {
	return s.authorizeAccounts(ctx, session, actor, "Antigravity", requireAntigravity)
}

// requireAntigravityAccounts is requireAntigravity for the account picker, which polls while usage loads.
func (s *appServer) requireAntigravityAccounts(ctx context.Context) error {
	if err := s.antigravityUsagePolicy.allow(ctx); err != nil {
		return err
	}
	if err := antigravity.Installed(""); err != nil {
		return errAntigravityNotInstalled(err)
	}
	return nil
}

// antigravityAccountErr keeps a refused change to an account from reaching a remote caller as a 500, which reads as "may have run".
func antigravityAccountErr(name string, err error) error {
	switch {
	case errors.Is(err, antigravity.ErrNotInstalled):
		return errAntigravityNotInstalled(err)
	case errors.Is(err, antigravity.ErrAccountNameTaken):
		return problems.AntigravityAccountNameTaken.New("another Antigravity account on this computer already uses this name").WithCause(err)
	case errors.Is(err, antigravity.ErrSignOutFailed):
		return problems.AntigravitySignOutFailed.New("Antigravity did not sign account " + name + " out, so it was not removed").WithCause(err)
	case errors.Is(err, antigravity.ErrDefaultAccount):
		return problem.Status(http.StatusUnprocessableEntity, "default is your existing Antigravity login, which can't be renamed or removed; sign out of it with `agy logout`").WithCause(err)
	case errors.Is(err, antigravity.ErrInvalidAccountName):
		return problem.Status(http.StatusUnprocessableEntity, "Antigravity account names contain 1–64 letters, numbers, dots, @, hyphens or underscores, cannot be . or .., and cannot end in .lock").WithCause(err)
	case errors.Is(err, fs.ErrNotExist):
		return problem.Status(http.StatusNotFound, "Antigravity account "+name+" is not on this computer").WithCause(err)
	}
	return err
}

func (s *appServer) readAntigravityAccounts(ctx context.Context, namesOnly, cached, refresh, remote bool) ([]serverapi.AntigravityAccount, error) {
	names, err := antigravity.Accounts()
	if err != nil {
		return nil, err
	}
	accounts := make([]serverapi.AntigravityAccount, len(names))
	if namesOnly {
		for i, name := range names {
			accounts[i].Name = name
		}
	} else {
		for i, row := range s.antigravityUsage.rows.Accounts(ctx, names, !cached, refresh) {
			accounts[i] = datedAntigravityAccount(row, remote)
		}
	}
	labels := antigravity.AccountDisplayNames(names)
	for i := range accounts {
		accounts[i].DisplayName = labels[accounts[i].Name]
		for _, ls := range s.antigravityAccountSessions(accounts[i].Name, remote) {
			accounts[i].Sessions = append(accounts[i].Sessions, ls.currentId())
		}
	}
	return accounts, nil
}

func (s *appServer) registerAntigravityAccountRoutes(api huma.API) {
	type output struct {
		Body []serverapi.AntigravityAccount
	}
	type Query struct {
		RemoteUser string `header:"X-PW-User"`
		Account    string `query:"account"`
		NamesOnly  bool   `query:"namesOnly"`
		Cached     bool   `query:"cached"`
		Refresh    bool   `query:"refresh"`
	}
	list := func(ctx context.Context, in Query) (*output, error) {
		accounts, err := s.readAntigravityAccounts(ctx, in.NamesOnly, in.Cached, in.Refresh, in.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		if in.Account != "" {
			accounts = slices.DeleteFunc(accounts, func(a serverapi.AntigravityAccount) bool { return !antigravity.SameAccount(a.Name, in.Account) })
		}
		return &output{Body: accounts}, nil
	}
	type input struct{ Query }
	huma.Get(api, "/v1/antigravity/accounts", func(ctx context.Context, in *input) (*output, error) {
		if err := s.requireAntigravityAccounts(ctx); err != nil {
			return nil, err
		}
		if in.RemoteUser != "" && !loadRemotePolicy().remoteStart {
			return nil, mapSessionErr(errRemoteStartOff)
		}
		return list(ctx, in.Query)
	})
	type sessionInput struct {
		Id string `path:"id"`
		Query
	}
	huma.Get(api, "/v1/sessions/{id}/antigravity/accounts", func(ctx context.Context, in *sessionInput) (*output, error) {
		if err := s.requireAntigravityAccounts(ctx); err != nil {
			return nil, err
		}
		if _, err := s.steeredSession(in.Id, in.RemoteUser != ""); err != nil {
			return nil, err
		}
		return list(ctx, in.Query)
	})

	type selectInput struct {
		RemoteUser string `header:"X-PW-User"`
		Body       struct {
			Name string `json:"name"`
		}
	}
	huma.Post(api, "/v1/antigravity/account", func(ctx context.Context, in *selectInput) (*struct{}, error) {
		if in.RemoteUser != "" {
			return nil, problems.HostOnly.New("the account new Antigravity sessions start on is chosen on the session host")
		}
		release, err := antigravityAccountUse.claim(in.Body.Name)
		if err != nil {
			return nil, err
		}
		defer release()
		if err := prepareAntigravityAccount(ctx, s.sdkClient(), in.Body.Name); err != nil {
			return nil, antigravityAccountErr(in.Body.Name, err)
		}
		return &struct{}{}, settings.SaveCodeAntigravityAccount(in.Body.Name)
	})

	type removeInput struct {
		Name       string `path:"name"`
		RemoteUser string `header:"X-PW-User"`
	}
	huma.Delete(api, "/v1/antigravity/accounts/{name}", func(ctx context.Context, in *removeInput) (*struct{}, error) {
		if _, err := s.authorizeAntigravityAccounts(ctx, "", in.RemoteUser); err != nil {
			return nil, err
		}
		if antigravity.AccountName(in.Name) == "default" {
			return nil, antigravityAccountErr(in.Name, antigravity.ErrDefaultAccount)
		}
		inUse := func() bool { return s.antigravityAccountInUse(in.Name) }
		release, err := antigravityAccountUse.reserve(in.Name, inUse)
		if err != nil {
			return nil, err
		}
		defer release()
		resume, err := antigravityReads.stop(ctx, in.Name)
		if err != nil {
			return nil, err
		}
		defer func() {
			resume()
			s.antigravityUsage.rows.Forget(in.Name)
		}()
		free := func() error {
			if inUse() {
				return antigravityAccountUse.errInUse(in.Name)
			}
			return nil
		}
		if err := antigravity.RemoveAccount(ctx, in.Name, free); err != nil {
			return nil, antigravityAccountErr(in.Name, err)
		}
		antigravityModels.forget(in.Name)
		sweepAntigravityLogins(ctx)
		return &struct{}{}, settings.ForgetCodeAntigravityAccount(in.Name)
	})

	type renameInput struct {
		Name       string `path:"name" pattern:"^[A-Za-z0-9_.@-]{1,64}$"`
		RemoteUser string `header:"X-PW-User"`
		Body       serverapi.ClaudeAccountRenameRequest
	}
	huma.Post(api, "/v1/antigravity/accounts/{name}/rename", func(ctx context.Context, in *renameInput) (*struct{}, error) {
		if _, err := s.authorizeAntigravityAccounts(ctx, "", in.RemoteUser); err != nil {
			return nil, err
		}
		release, err := antigravityAccountUse.claim(in.Name)
		if err != nil {
			return nil, err
		}
		defer release()
		return &struct{}{}, antigravityAccountErr(in.Name, antigravity.RenameAccount(ctx, in.Name, in.Body.DisplayName))
	})

	type moveInput struct {
		Name       string `path:"name"`
		RemoteUser string `header:"X-PW-User"`
		Body       serverapi.ClaudeAccountMoveRequest
	}
	type moveOutput struct {
		Body serverapi.ClaudeAccountMoveResponse
	}
	huma.Post(api, "/v1/antigravity/accounts/{name}/move", func(ctx context.Context, in *moveInput) (*moveOutput, error) {
		if err := s.requireAntigravityAccounts(ctx); err != nil {
			return nil, err
		}
		moved, err := s.moveAntigravityAccountSessions(ctx, in.Name, in.Body.To, in.Body.Except, in.RemoteUser != "")
		if err != nil {
			return nil, antigravityAccountErr(in.Body.To, err)
		}
		return &moveOutput{Body: serverapi.ClaudeAccountMoveResponse{Moved: moved}}, nil
	})
}

// handleAntigravityAccountHold claims an account until the request ends, for a sign-in a terminal runs itself.
func (s *appServer) handleAntigravityAccountHold(w http.ResponseWriter, r *http.Request) {
	s.holdAccount(w, r, "Antigravity", &antigravityAccountUse, s.pauseAntigravityAccount)
}
