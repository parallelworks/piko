package piko

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/claudeusage"
	"github.com/parallelworks/piko/internal/cliaccount"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"golang.org/x/sync/errgroup"
)

func (a *Agent) ClaudeAccount() string {
	if a.parentRoot != nil {
		return a.parentRoot.ClaudeAccount()
	}
	return a.ownClaudeAccount()
}

func (a *Agent) ownClaudeAccount() string {
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	return claudecode.AccountName(a.claudeAccount)
}

func (a *Agent) syncClaudeAccount() string {
	account := a.ClaudeAccount()
	if a.parentRoot != nil && a.ownClaudeAccount() != account {
		a.setClaudeAccount(account)
	}
	return account
}

func (a *Agent) setClaudeAccount(name string) {
	a.modelMetadataMu.Lock()
	a.modelMu.Lock()
	changed := claudecode.AccountName(a.claudeAccount) != claudecode.AccountName(name)
	a.claudeAccount = name
	active := serverapi.IsClaudeModel(a.model)
	a.modelMu.Unlock()
	if !changed {
		a.modelMetadataMu.Unlock()
		return
	}
	for model := range a.contextWindows {
		if serverapi.IsClaudeModel(model) {
			delete(a.contextWindows, model)
		}
	}
	for model := range a.learnedWindows {
		if serverapi.IsClaudeModel(model) {
			delete(a.learnedWindows, model)
		}
	}
	if serverapi.IsClaudeModel(a.contextRefreshModel) {
		a.contextRefreshTried = false
	}
	if active {
		a.apiContextWindow = 0
		a.modelMetadataLoaded = false
		a.usage.SetContextLimit(defaultContextWindow, true)
	}
	a.modelMetadataMu.Unlock()
	if active {
		a.seedClaudeContextWindow()
		a.refreshLiveContextEstimate()
	}
	if a.parentRoot == nil {
		// An idle child would otherwise size /compact and /context against the previous profile.
		for _, child := range a.liveSubagents() {
			child.syncClaudeAccount()
		}
	}
}

func (a *Agent) prepareClaudeAccount(ctx context.Context, name string) error {
	if err := requireClaudeCode(ctx, a.currentClient()); err != nil {
		return err
	}
	cfg, err := claudeAccountConfig(a.currentClient(), name)
	if err != nil {
		return err
	}
	if err := claudecode.CheckSubscription(ctx, cfg); err != nil {
		return err
	}
	if _, err := a.claudeModels.forAccount(name).loadConfig(ctx, true, cfg); err != nil {
		return err
	}
	a.headerMu.Lock()
	header := a.sessionHeaderLocked()
	id, path := header.ClaudeSessionID, header.ClaudeTranscriptPath
	a.headerMu.Unlock()
	if id != "" && path == "" {
		previous, err := claudeAccountConfig(a.currentClient(), a.ClaudeAccount())
		// A removed profile took its transcript with it; the next turn restarts Claude from PW's history.
		if errors.Is(err, fs.ErrNotExist) {
			a.headerMu.Lock()
			a.sessionHeaderLocked().clearClaudeRuntime()
			a.headerMu.Unlock()
			return nil
		}
		if err != nil {
			return err
		}
		path, err = claudecode.FindTranscript(previous, id)
		if err != nil {
			return err
		}
		a.headerMu.Lock()
		a.sessionHeaderLocked().ClaudeTranscriptPath = path
		a.headerMu.Unlock()
	}
	return nil
}

func handleClaudeCode(ctx context.Context, a *Agent, args string) (string, error) {
	return claudeAccountCommand(ctx, a, args, true)
}

func claudeAccountCommand(ctx context.Context, a *Agent, args string, persist bool) (string, error) {
	root := a.subagentRoot()
	if err := requireClaudeCode(ctx, root.currentClient()); err != nil {
		return "", err
	}
	words := strings.Fields(args)
	if len(words) == 2 && words[0] == "use" {
		release, err := claudeAccountUse.claim(words[1])
		if err != nil {
			return "", err
		}
		defer release()
		if err := root.prepareClaudeAccount(ctx, words[1]); err != nil {
			return "", err
		}
		same := words[1] == root.ClaudeAccount() && words[1] == root.nextClaudeAccount()
		held := root.changeTurnSettings(serverapi.SessionSettingsPatch{ClaudeAccount: new(words[1]), PersistClaudeAccount: persist})
		if hold, ok := root.turnHold.(interface {
			resendSignedOut(backend string, remote bool)
		}); ok {
			defer hold.resendSignedOut(backendClaudeCode, !persist)
		}
		if same {
			return "Already using Claude Code account: " + words[1], nil
		}
		message := "Claude Code account: " + words[1]
		if held {
			message += root.heldSettingTiming()
		}
		answer := root.announce(message)
		if a != root {
			// The main session files the change, but the subagent's view that asked still shows it.
			answer = message
		}
		return answer, nil
	}
	if !persist {
		return "", problems.HostOnly.New("sign in to Claude Code on the machine hosting the session")
	}
	return "Use /claude-code to manage accounts, /claude-code login <name> to sign in, /claude-code use <name> to select an account, or /claude-code remove <name> to remove one.", nil
}

func (s *appServer) readClaudeAccounts(ctx context.Context, namesOnly, cached, refresh, remote bool) ([]serverapi.ClaudeAccount, error) {
	if !claudecode.Installed() {
		return nil, errClaudeNotInstalled()
	}
	names, err := claudecode.Accounts()
	if err != nil {
		return nil, err
	}
	var accounts []serverapi.ClaudeAccount
	if namesOnly {
		accounts = make([]serverapi.ClaudeAccount, len(names))
		for i, name := range names {
			accounts[i] = serverapi.ClaudeAccount{Name: name}
		}
	} else {
		reads := s.claudeUsage.cache.Accounts(ctx, names, !cached, refresh)
		accounts = make([]serverapi.ClaudeAccount, len(reads))
		for i, read := range reads {
			accounts[i] = read.Account
			if read.Err != nil {
				accounts[i].Error, accounts[i].ErrorCode = read.Err.Error(), string(claudeUsageFailure(read.Err).Code)
			}
		}
	}
	labels := claudecode.AccountDisplayNames(names)
	for i := range accounts {
		accounts[i].DisplayName = labels[accounts[i].Name]
		if remote && accounts[i].ErrorCode != "" {
			accounts[i].Error = claudeUsageFailureDetail(problem.Code(accounts[i].ErrorCode))
		}
		for _, ls := range s.claudeAccountSessions(accounts[i].Name, remote) {
			accounts[i].Sessions = append(accounts[i].Sessions, ls.currentId())
		}
	}
	return accounts, nil
}

// onlyClaudeAccount keeps the account whose profile name opens, listed under its name on disk; an empty name keeps all.
// It takes rows already read, as reading usage for fewer accounts drops the others from its cache.
func onlyClaudeAccount(accounts []serverapi.ClaudeAccount, name string) []serverapi.ClaudeAccount {
	if name == "" {
		return accounts
	}
	return slices.DeleteFunc(accounts, func(a serverapi.ClaudeAccount) bool { return !claudecode.SameProfile(a.Name, name) })
}

// claudeAccountSessions are the live sessions running Claude Code on name, after any switch held for their turn, that a caller may move off it.
func (s *appServer) claudeAccountSessions(name string, remote bool) []*liveSession {
	return s.accountSessions(remote, func(a *Agent) bool {
		return sameAccount(a.nextClaudeAccount(), name) && runsOnClaudeCode(a.nextModel())
	})
}

// accountSessions are the live sessions whose next turn runs on the account runs reports, that a caller may move off it.
func (s *appServer) accountSessions(remote bool, runs func(*Agent) bool) []*liveSession {
	s.mu.Lock()
	live := slices.Collect(maps.Values(s.sessions))
	s.mu.Unlock()
	live = slices.DeleteFunc(live, func(ls *liveSession) bool {
		return !runs(ls.agent) || remote && (!ls.agent.RemoteControl() || ls.refuseRemoteDrive(true) != nil || ls.refuseForeignOwner() != nil)
	})
	slices.SortFunc(live, func(a, b *liveSession) int { return strings.Compare(a.currentId(), b.currentId()) })
	return live
}

// moveClaudeAccountSessions switches the sessions claudeAccountSessions names, but for except, to another account.
func (s *appServer) moveClaudeAccountSessions(ctx context.Context, from, to, except string, remote bool) ([]string, error) {
	if sameAccount(from, to) {
		return []string{}, nil
	}
	return patchSessions(ctx, s.claudeAccountSessions(from, remote), except, serverapi.SessionSettingsPatch{ClaudeAccount: &to}, remote)
}

// patchSessions applies p to the sessions but for except. It answers with those it changed, and fails only when it changed none.
func patchSessions(ctx context.Context, sessions []*liveSession, except string, p serverapi.SessionSettingsPatch, remote bool) ([]string, error) {
	moved := []string{}
	sessions = slices.DeleteFunc(sessions, func(ls *liveSession) bool { return ls.currentId() == except })
	ids, errs := make([]string, len(sessions)), make([]error, len(sessions))
	// Together, the switches share one load of the account's models rather than each starting Claude Code again.
	var switches errgroup.Group
	switches.SetLimit(8)
	for i, ls := range sessions {
		ids[i] = ls.currentId()
		switches.Go(func() error {
			_, errs[i] = ls.patchSettings(ctx, p, remote)
			return nil
		})
	}
	_ = switches.Wait()
	var failed error
	for i, id := range ids {
		if errs[i] != nil {
			if failed == nil {
				failed = errs[i]
			}
			continue
		}
		moved = append(moved, id)
	}
	if len(moved) == 0 && failed != nil {
		return nil, failed
	}
	return moved, nil
}

func formatClaudeAccountUsage(info *claudecode.UsageInfo) (string, error) {
	return formatClaudeUsage(info, absoluteReset(time.Local))
}

func readClaudeAccountUsage(ctx context.Context, policy claudecode.Policy, name string) claudeusage.Read {
	read := claudeusage.Read{Account: serverapi.ClaudeAccount{Name: name}}
	entry := &read.Account
	cfg, err := claudecode.AccountConfig(name)
	cfg.Policy = policy
	if err == nil {
		var status claudecode.AuthStatus
		status, err = claudecode.SubscriptionStatus(ctx, cfg)
		entry.Email = status.Email
		entry.Plan = strings.ReplaceAll(status.SubscriptionType, "team", "group")
	}
	if err == nil {
		var usage *claudecode.UsageInfo
		usage, err = claudecode.GetUsage(ctx, cfg)
		if err == nil {
			entry.Usage, err = formatClaudeAccountUsage(usage)
		}
		if err == nil {
			read.Info = usage
			for _, limit := range usage.RateLimits.Limits {
				switch limit.Kind {
				case "session":
					entry.FiveHourUsedPercent = limit.Percent
					entry.FiveHourResetsAt = limit.ResetsAt
				case "weekly_all":
					entry.WeeklyUsedPercent = limit.Percent
					entry.WeeklyResetsAt = limit.ResetsAt
				}
			}
			if len(usage.RateLimits.Limits) == 0 {
				if usage.RateLimits.FiveHour != nil {
					entry.FiveHourUsedPercent = usage.RateLimits.FiveHour.Utilization
					entry.FiveHourResetsAt = usage.RateLimits.FiveHour.ResetsAt
				}
				if usage.RateLimits.SevenDay != nil {
					entry.WeeklyUsedPercent = usage.RateLimits.SevenDay.Utilization
					entry.WeeklyResetsAt = usage.RateLimits.SevenDay.ResetsAt
				}
			}
		}
	}
	switch {
	case errors.Is(err, claudecode.ErrNoUsageLimits):
		read.NoLimits = true
		entry.Usage = serverapi.ClaudeUsageLimitsUnavailable
	case err != nil:
		read.Err = err
		entry.SignInRequired = errors.Is(err, claudecode.ErrSignInRequired)
	}
	return read
}

func (s *appServer) registerClaudeAccountRoutes(api huma.API) {
	type selectInput struct {
		RemoteUser string `header:"X-PW-User"`
		Body       struct {
			Name string `json:"name"`
		}
	}
	huma.Post(api, "/v1/claude-code/account", func(ctx context.Context, in *selectInput) (*struct{}, error) {
		client := s.sdkClient()
		if err := requireClaudeCode(ctx, client); err != nil {
			return nil, err
		}
		if in.RemoteUser != "" {
			return nil, problems.HostOnly.New("Claude accounts are managed on the session host")
		}
		release, err := claudeAccountUse.claim(in.Body.Name)
		if err != nil {
			return nil, err
		}
		defer release()
		cfg, err := claudeAccountConfig(client, in.Body.Name)
		if err != nil {
			return nil, err
		}
		if _, err := s.claudeModels.forAccount(in.Body.Name).loadConfig(ctx, true, cfg); err != nil {
			return nil, err
		}
		if err := settings.SaveCodeClaudeAccount(in.Body.Name); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	type removeInput struct {
		Name       string `path:"name"`
		RemoteUser string `header:"X-PW-User"`
	}
	huma.Delete(api, "/v1/claude-code/accounts/{name}", func(ctx context.Context, in *removeInput) (*struct{}, error) {
		if _, err := s.authorizeClaudeAccounts(ctx, "", in.RemoteUser); err != nil {
			return nil, err
		}
		if claudecode.AccountName(in.Name) == "default" {
			return nil, claudeAccountRemoveErr(in.Name, claudecode.ErrDefaultAccount)
		}
		release, err := claudeAccountUse.reserve(in.Name, func() bool { return s.claudeAccountInUse(in.Name) })
		if err != nil {
			return nil, err
		}
		defer release()
		free := func() error {
			if s.claudeAccountInUse(in.Name) {
				return claudeAccountUse.errInUse(in.Name)
			}
			return nil
		}
		if err := claudecode.RemoveAccount(ctx, in.Name, s.claudePolicy, free); err != nil {
			return nil, claudeAccountRemoveErr(in.Name, err)
		}
		if err := settings.ForgetCodeClaudeAccount(in.Name); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	type renameInput struct {
		Name       string `path:"name" pattern:"^[A-Za-z0-9_.@-]{1,64}$"`
		RemoteUser string `header:"X-PW-User"`
		Body       serverapi.ClaudeAccountRenameRequest
	}
	huma.Post(api, "/v1/claude-code/accounts/{name}/rename", func(ctx context.Context, in *renameInput) (*struct{}, error) {
		if _, err := s.authorizeClaudeAccounts(ctx, "", in.RemoteUser); err != nil {
			return nil, err
		}
		release, err := claudeAccountUse.claim(in.Name)
		if err != nil {
			return nil, err
		}
		defer release()
		if err := claudecode.RenameAccount(ctx, in.Name, in.Body.DisplayName); err != nil {
			return nil, claudeAccountRenameErr(in.Name, err)
		}
		return &struct{}{}, nil
	})

	type moveInput struct {
		Name       string `path:"name"`
		RemoteUser string `header:"X-PW-User"`
		Body       serverapi.ClaudeAccountMoveRequest
	}
	type moveOutput struct {
		Body serverapi.ClaudeAccountMoveResponse
	}
	huma.Post(api, "/v1/claude-code/accounts/{name}/move", func(ctx context.Context, in *moveInput) (*moveOutput, error) {
		if err := s.requireClaudeAccounts(ctx); err != nil {
			return nil, err
		}
		moved, err := s.moveClaudeAccountSessions(ctx, in.Name, in.Body.To, in.Body.Except, in.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		return &moveOutput{Body: serverapi.ClaudeAccountMoveResponse{Moved: moved}}, nil
	})

	type input struct {
		RemoteUser string `header:"X-PW-User"`
		Account    string `query:"account"`
		NamesOnly  bool   `query:"namesOnly"`
		Cached     bool   `query:"cached"`
		Refresh    bool   `query:"refresh"`
	}
	type output struct{ Body []serverapi.ClaudeAccount }
	huma.Get(api, "/v1/claude-code/account-names", func(ctx context.Context, in *input) (*struct{ Body []string }, error) {
		if err := s.requireClaudeAccounts(ctx); err != nil {
			return nil, err
		}
		if in.RemoteUser != "" {
			return nil, problems.HostOnly.New("Claude accounts are managed on the session host")
		}
		names, err := claudecode.Accounts()
		if err != nil {
			return nil, err
		}
		return &struct{ Body []string }{Body: names}, nil
	})
	huma.Get(api, "/v1/claude-code/accounts", func(ctx context.Context, in *input) (*output, error) {
		if err := s.requireClaudeAccounts(ctx); err != nil {
			return nil, err
		}
		if in.RemoteUser != "" && !loadRemotePolicy().remoteStart {
			return nil, mapSessionErr(errRemoteStartOff)
		}
		accounts, err := s.readClaudeAccounts(ctx, in.NamesOnly, in.Cached, in.Refresh, in.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		return &output{Body: onlyClaudeAccount(accounts, in.Account)}, nil
	})
	type sessionInput struct {
		Id         string `path:"id"`
		RemoteUser string `header:"X-PW-User"`
		Account    string `query:"account"`
		NamesOnly  bool   `query:"namesOnly"`
		Cached     bool   `query:"cached"`
		Refresh    bool   `query:"refresh"`
	}
	huma.Get(api, "/v1/sessions/{id}/claude-code/accounts", func(ctx context.Context, in *sessionInput) (*output, error) {
		if err := s.requireClaudeAccounts(ctx); err != nil {
			return nil, err
		}
		if _, err := s.steeredSession(in.Id, in.RemoteUser != ""); err != nil {
			return nil, err
		}
		accounts, err := s.readClaudeAccounts(ctx, in.NamesOnly, in.Cached, in.Refresh, in.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		return &output{Body: onlyClaudeAccount(accounts, in.Account)}, nil
	})
}

func claudeAccountRenameErr(name string, err error) error {
	switch {
	case errors.Is(err, claudecode.ErrAccountNameTaken):
		return problems.ClaudeAccountNameTaken.New("another Claude Code account on this computer already uses this name").WithCause(err)
	case errors.Is(err, claudecode.ErrDefaultAccount):
		return problem.Status(http.StatusUnprocessableEntity, "default is reserved for your existing Claude login and cannot be renamed").WithCause(err)
	case errors.Is(err, claudecode.ErrInvalidAccountName):
		return problem.Status(http.StatusUnprocessableEntity, "Claude account names contain 1–64 letters, numbers, dots, @, hyphens or underscores, cannot be . or .., and cannot end in .lock").WithCause(err)
	case errors.Is(err, fs.ErrNotExist):
		return problem.Status(http.StatusNotFound, "Claude account "+name+" is not on this computer").WithCause(err)
	}
	return err
}

// claudeAccountRemoveErr keeps a refused removal from reaching a remote caller as a 500, which reads as "may have run".
func claudeAccountRemoveErr(name string, err error) error {
	switch {
	case errors.Is(err, claudecode.ErrSignOutFailed):
		return problems.ClaudeSignOutFailed.New("Claude Code did not sign Claude account " + name + " out, so it was not removed").WithCause(err)
	case errors.Is(err, claudecode.ErrDefaultAccount):
		return problem.Status(http.StatusUnprocessableEntity, "default is your existing Claude login; sign out of it with `claude auth logout`").WithCause(err)
	case errors.Is(err, claudecode.ErrInvalidAccountName):
		return problem.Status(http.StatusUnprocessableEntity, "Claude account names contain 1–64 letters, numbers, dots, @, hyphens or underscores, and cannot be . or ..").WithCause(err)
	case errors.Is(err, fs.ErrNotExist):
		return problem.Status(http.StatusNotFound, "Claude account "+name+" is not on this computer").WithCause(err)
	}
	return err
}

// accountClaims holds an account of one CLI from its existence check until its sessions show it in use, so a removal can't land between.
type accountClaims struct {
	errRemoving, errInUse func(name string) error

	mu       sync.Mutex
	held     map[string]int
	removing map[string]bool
}

// claudeAccountUse is process-wide, like the Claude profiles it guards.
var claudeAccountUse = accountClaims{
	errRemoving: func(name string) error {
		return problems.ClaudeAccountRemoving.New("Claude account " + name + " is being removed from this computer")
	},
	errInUse: func(name string) error {
		return problems.ClaudeAccountInUse.New("a session or sign-in on this computer uses Claude account " + name)
	},
}

// sameAccount reports whether two names can open one profile, which guards a profile in use. A process runs as the one name it was started with.
func sameAccount(a, b string) bool {
	return cliaccount.Key(a) == cliaccount.Key(b)
}

func (c *accountClaims) claim(name string) (func(), error) {
	key := cliaccount.Key(name)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.removing[key] {
		return nil, c.errRemoving(cliaccount.Name(name))
	}
	if c.held == nil {
		c.held = map[string]int{}
	}
	c.held[key]++
	return sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.held[key]--; c.held[key] == 0 {
			delete(c.held, key)
		}
	}), nil
}

// claimHeld claims the accounts a held patch switches to, so neither is unclaimed between leaving the hold and becoming current.
func claimHeld(p *serverapi.SessionSettingsPatch) func() {
	if p == nil {
		return func() {}
	}
	claude, antigravity := claudeAccountUse.claimPicked(p.ClaudeAccount), antigravityAccountUse.claimPicked(p.AntigravityAccount)
	return func() {
		claude()
		antigravity()
	}
}

func (c *accountClaims) claimPicked(name *string) func() {
	if name == nil {
		return func() {}
	}
	release, err := c.claim(*name)
	if err != nil {
		return func() {}
	}
	return release
}

func (c *accountClaims) reserve(name string, inUse func() bool) (func(), error) {
	name = cliaccount.Name(name)
	key := cliaccount.Key(name)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.removing[key] {
		return nil, c.errRemoving(name)
	}
	if c.held[key] > 0 || inUse() {
		return nil, c.errInUse(name)
	}
	if c.removing == nil {
		c.removing = map[string]bool{}
	}
	c.removing[key] = true
	return sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.removing, key)
	}), nil
}

func (s *appServer) claudeAccountInUse(name string) bool {
	return s.claudeLogins.signingIn(name) || len(s.accountSessions(false, func(a *Agent) bool {
		return sameAccount(a.ClaudeAccount(), name) || sameAccount(a.nextClaudeAccount(), name)
	})) > 0
}

func (r *ClientRunner) ClaudeAccountNames(ctx context.Context) ([]string, error) {
	var names []string
	err := r.conn.call(ctx, http.MethodGet, "/v1/claude-code/account-names", nil, &names)
	if daemonRouteMissing(err) {
		return nil, errors.New("restart the piko daemon to load account suggestions")
	}
	return names, err
}

// ClaudeAccounts answers from the daemon's cache; rows it is still refreshing come back marked Refreshing.
func (r *ClientRunner) ClaudeAccounts(ctx context.Context, refresh bool) ([]serverapi.ClaudeAccount, error) {
	var out []serverapi.ClaudeAccount
	err := r.conn.call(ctx, http.MethodGet, "/v1/claude-code/accounts?cached=true&refresh="+strconv.FormatBool(refresh), nil, &out)
	if daemonRouteMissing(err) {
		return nil, errors.New("restart the piko daemon to manage Claude accounts")
	}
	return out, err
}
func (r *ClientRunner) ClaudeAccount() string {
	r.mu.Lock()
	name := r.state.ClaudeAccount
	if r.pendingCreate != nil && r.pendingCreate.ClaudeAccount != "" {
		name = r.pendingCreate.ClaudeAccount
	}
	r.mu.Unlock()
	if name == "" && !r.Remote() {
		name = config.LoadUser().ClaudeAccount
	}
	return claudecode.AccountName(name)
}
func (r *ClientRunner) SelectClaudeAccount(ctx context.Context, name string) error {
	if r.SessionId() == "" {
		err := r.conn.call(ctx, http.MethodPost, "/v1/claude-code/account", map[string]string{"name": name}, nil)
		if err == nil {
			r.mu.Lock()
			if r.pendingCreate != nil {
				r.pendingCreate.ClaudeAccount = name
				r.picked.ClaudeAccount = &name
			}
			r.state.ClaudeAccount = name
			r.mu.Unlock()
		}
		return err
	}

	var state serverapi.SessionState
	err := r.conn.call(ctx, http.MethodPatch, "/v1/sessions/"+url.PathEscape(r.currentSession())+"/settings", serverapi.SessionSettingsPatch{ClaudeAccount: new(name)}, &state)
	if err == nil && state.ClaudeAccount == "" {
		return errors.New("restart the piko daemon to select Claude accounts")
	}
	if err == nil {
		r.setState(state)
	}
	return err
}

// MoveClaudeAccountSessions moves the daemon's other live sessions on from to to, answering with those it moved.
func (r *ClientRunner) MoveClaudeAccountSessions(ctx context.Context, from, to string) ([]string, error) {
	var out serverapi.ClaudeAccountMoveResponse
	err := r.conn.call(ctx, http.MethodPost, "/v1/claude-code/accounts/"+url.PathEscape(from)+"/move", serverapi.ClaudeAccountMoveRequest{To: to, Except: r.currentSession()}, &out)
	if daemonRouteMissing(err) {
		return nil, errors.New("restart the piko daemon to move sessions between Claude accounts")
	}
	return out.Moved, err
}

func (r *ClientRunner) RemoveClaudeAccount(ctx context.Context, name string) error {
	err := r.conn.call(ctx, http.MethodDelete, "/v1/claude-code/accounts/"+url.PathEscape(name), nil, nil)
	if daemonRouteMissing(err) {
		return errors.New("restart the piko daemon to remove Claude accounts")
	}
	if err == nil {
		r.mu.Lock()
		if r.pendingCreate != nil && claudecode.AccountName(r.pendingCreate.ClaudeAccount) == name {
			r.pendingCreate.ClaudeAccount = ""
		}
		if claudecode.AccountName(r.state.ClaudeAccount) == name {
			r.state.ClaudeAccount = ""
		}
		r.mu.Unlock()
	}
	return err
}

// ClaudeLoginCommand returns the sign-in to run in this terminal and the release of the daemon's hold on its account, which keeps a removal off it until the sign-in ends.
func (r *ClientRunner) ClaudeLoginCommand(name string) (*exec.Cmd, func(), error) {
	if r.Remote() {
		return nil, nil, errors.New("sign in on the machine hosting the session")
	}
	if err := requireClaudeCode(r.ctx, r.CurrentClient()); err != nil {
		return nil, nil, err
	}
	release, err := r.conn.holdClaudeAccount(r.ctx, name)
	if err != nil {
		return nil, nil, err
	}
	cmd, err := claudecode.LoginCommand(r.ctx, name, claudePolicy(r.CurrentClient()))
	if err != nil {
		release()
		return nil, nil, err
	}
	return cmd, release, nil
}

func (c *daemonConn) holdClaudeAccount(ctx context.Context, name string) (func(), error) {
	return c.holdAccount(ctx, claudeAccountHoldPath(name))
}

// holdAccount keeps a request open on the daemon for as long as the account whose hold is at path is held; closing it, or this process dying, lets go.
func (c *daemonConn) holdAccount(ctx context.Context, path string) (func(), error) {
	ctx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://daemon"+path, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		err := &daemonAPIError{Status: resp.StatusCode, Message: decodeDaemonError(resp)}
		resp.Body.Close()
		cancel()
		if daemonRouteMissing(err) {
			return func() {}, nil
		}
		return nil, err
	}
	return sync.OnceFunc(func() {
		cancel()
		resp.Body.Close()
	}), nil
}

func claudeAccountHoldPath(name string) string {
	return "/v1/claude-code/accounts/" + url.PathEscape(name) + "/hold"
}

// maxAccountHold bounds a hold whose client stopped reading without closing the connection.
const maxAccountHold = time.Hour

// handleClaudeAccountHold claims an account until the request ends, for a sign-in a terminal runs itself.
func (s *appServer) handleClaudeAccountHold(w http.ResponseWriter, r *http.Request) {
	s.holdAccount(w, r, "Claude", &claudeAccountUse, func(context.Context, string) (func(), error) { return func() {}, nil })
}

// pauseClaudeAccount drops what was read of the account once its sign-in is over, which may be another login's.
func (s *appServer) pauseClaudeAccount(_ context.Context, account string) (func(), error) {
	return func() { s.claudeUsage.cache.Forget(account) }, nil
}

func (s *appServer) holdAccount(w http.ResponseWriter, r *http.Request, product string, use *accountClaims, pause func(context.Context, string) (func(), error)) {
	if r.Header.Get(serverapi.UserHeader) != "" {
		problem.Write(w, problems.HostOnly.New(product+" accounts are managed on the session host"))
		return
	}
	name := chi.URLParam(r, "name")
	release, err := use.claim(name)
	if err != nil {
		writeStatusError(w, err)
		return
	}
	defer release()
	resume, err := pause(r.Context(), name)
	if err != nil {
		writeStatusError(w, err)
		return
	}
	defer resume()
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	timer := time.NewTimer(maxAccountHold)
	defer timer.Stop()
	select {
	case <-r.Context().Done():
	case <-s.ctx.Done():
	case <-timer.C:
	}
}
