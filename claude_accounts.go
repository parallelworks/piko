package code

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
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/foundation/problem"
	parallelworks "github.com/parallelworks/sdk/go/v7"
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
	cfg, err := claudeAccountConfig(a.currentClient(), name, false)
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
		previous, err := claudeAccountConfig(a.currentClient(), a.ClaudeAccount(), false)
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
	a = a.subagentRoot()
	if err := requireClaudeCode(ctx, a.currentClient()); err != nil {
		return "", err
	}
	words := strings.Fields(args)
	if len(words) == 2 && words[0] == "use" {
		if err := a.prepareClaudeAccount(ctx, words[1]); err != nil {
			return "", err
		}
		held := a.changeTurnSettings(serverapi.SessionSettingsPatch{ClaudeAccount: new(words[1]), PersistClaudeAccount: persist})
		message := "Claude Code account: " + words[1]
		if held {
			message += " (applies after this turn)"
		}
		return message, nil
	}
	if !persist {
		return "", problems.HostOnly.New("sign in to Claude Code on the machine hosting the session")
	}
	return "Use /claude-code to manage accounts, /claude-code login <name> to sign in, /claude-code use <name> to select an account, or /claude-code remove <name> to remove one.", nil
}

func (s *appServer) readClaudeAccounts(ctx context.Context, namesOnly, cached, refresh bool) ([]serverapi.ClaudeAccount, error) {
	if !claudecode.Installed() {
		return nil, claudecode.ErrNotInstalled
	}
	names, err := claudecode.Accounts()
	if err != nil {
		return nil, err
	}
	if namesOnly {
		out := make([]serverapi.ClaudeAccount, len(names))
		for i, name := range names {
			out[i] = serverapi.ClaudeAccount{Name: name}
		}
		return out, nil
	}
	return s.claudeUsage.accounts(ctx, names, !cached, refresh), nil
}

func readClaudeAccountUsage(ctx context.Context, client *parallelworks.Client, name string) claudeUsageRead {
	read := claudeUsageRead{account: serverapi.ClaudeAccount{Name: name}}
	entry := &read.account
	cfg, err := claudeAccountConfig(client, name, false)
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
			entry.Usage, err = formatClaudeUsage(usage, absoluteReset(time.Local))
		}
		if err == nil {
			read.info = usage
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
		read.noLimits = true
		entry.Usage = serverapi.ClaudeUsageLimitsUnavailable
	case err != nil:
		entry.Error = err.Error()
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
		if err := requireClaudeCode(ctx, s.sdkClient()); err != nil {
			return nil, err
		}
		if in.RemoteUser != "" {
			return nil, problems.HostOnly.New("Claude accounts are managed on the session host")
		}
		cfg, err := claudeAccountConfig(s.sdkClient(), in.Body.Name, false)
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
		free := func() error {
			if s.claudeAccountInUse(in.Name) {
				return problems.ClaudeAccountInUse.New("a session or sign-in on this computer uses Claude account " + in.Name)
			}
			return nil
		}
		if err := free(); err != nil {
			return nil, err
		}
		if err := claudecode.RemoveAccount(ctx, in.Name, s.claudePolicy, free); err != nil {
			return nil, claudeAccountRemoveErr(in.Name, err)
		}
		if err := settings.ForgetCodeClaudeAccount(in.Name); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	type input struct {
		RemoteUser string `header:"X-PW-User"`
		NamesOnly  bool   `query:"namesOnly"`
		Cached     bool   `query:"cached"`
		Refresh    bool   `query:"refresh"`
	}
	type output struct{ Body []serverapi.ClaudeAccount }
	huma.Get(api, "/v1/claude-code/account-names", func(ctx context.Context, in *input) (*struct{ Body []string }, error) {
		if err := requireClaudeCode(ctx, s.sdkClient()); err != nil {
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
		if err := requireClaudeCode(ctx, s.sdkClient()); err != nil {
			return nil, err
		}
		if in.RemoteUser != "" && !loadRemotePolicy().remoteStart {
			return nil, mapSessionErr(errRemoteStartOff)
		}
		accounts, err := s.readClaudeAccounts(ctx, in.NamesOnly, in.Cached, in.Refresh)
		if err != nil {
			return nil, err
		}
		return &output{Body: accounts}, nil
	})
	type sessionInput struct {
		Id         string `path:"id"`
		RemoteUser string `header:"X-PW-User"`
		NamesOnly  bool   `query:"namesOnly"`
		Cached     bool   `query:"cached"`
		Refresh    bool   `query:"refresh"`
	}
	huma.Get(api, "/v1/sessions/{id}/claude-code/accounts", func(ctx context.Context, in *sessionInput) (*output, error) {
		if err := requireClaudeCode(ctx, s.sdkClient()); err != nil {
			return nil, err
		}
		if _, err := s.steeredSession(in.Id, in.RemoteUser != ""); err != nil {
			return nil, err
		}
		accounts, err := s.readClaudeAccounts(ctx, in.NamesOnly, in.Cached, in.Refresh)
		if err != nil {
			return nil, err
		}
		return &output{Body: accounts}, nil
	})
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

func (s *appServer) claudeAccountInUse(name string) bool {
	if s.claudeLogins.signingIn(name) {
		return true
	}
	s.mu.Lock()
	live := slices.Collect(maps.Values(s.sessions))
	s.mu.Unlock()
	return slices.ContainsFunc(live, func(ls *liveSession) bool {
		held := ls.agent.heldTurnSettings().ClaudeAccount
		return ls.agent.ClaudeAccount() == name || held != nil && claudecode.AccountName(*held) == name
	})
}

func (r *ClientRunner) ClaudeAccountNames(ctx context.Context) ([]string, error) {
	var names []string
	err := r.conn.call(ctx, http.MethodGet, "/v1/claude-code/account-names", nil, &names)
	if daemonRouteMissing(err) {
		return nil, errors.New("restart the pw code daemon to load account suggestions")
	}
	return names, err
}

// ClaudeAccounts answers from the daemon's cache; rows it is still refreshing come back marked Refreshing.
func (r *ClientRunner) ClaudeAccounts(ctx context.Context, refresh bool) ([]serverapi.ClaudeAccount, error) {
	var out []serverapi.ClaudeAccount
	err := r.conn.call(ctx, http.MethodGet, "/v1/claude-code/accounts?cached=true&refresh="+strconv.FormatBool(refresh), nil, &out)
	if daemonRouteMissing(err) {
		return nil, errors.New("restart the pw code daemon to manage Claude accounts")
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
		name = settings.LoadCode().ClaudeAccount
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
			}
			r.state.ClaudeAccount = name
			r.mu.Unlock()
		}
		return err
	}

	var state serverapi.SessionState
	err := r.conn.call(ctx, http.MethodPatch, "/v1/sessions/"+url.PathEscape(r.currentSession())+"/settings", serverapi.SessionSettingsPatch{ClaudeAccount: new(name)}, &state)
	if err == nil && state.ClaudeAccount == "" {
		return errors.New("restart the pw code daemon to select Claude accounts")
	}
	if err == nil {
		r.setState(state)
	}
	return err
}
func (r *ClientRunner) RemoveClaudeAccount(ctx context.Context, name string) error {
	err := r.conn.call(ctx, http.MethodDelete, "/v1/claude-code/accounts/"+url.PathEscape(name), nil, nil)
	if daemonRouteMissing(err) {
		return errors.New("restart the pw code daemon to remove Claude accounts")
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

func (r *ClientRunner) ClaudeLoginCommand(name string) (*exec.Cmd, error) {
	if r.Remote() {
		return nil, errors.New("sign in on the machine hosting the session")
	}
	if err := requireClaudeCode(r.ctx, r.CurrentClient()); err != nil {
		return nil, err
	}
	return claudecode.LoginCommand(r.ctx, name, claudePolicy(r.CurrentClient()))
}
