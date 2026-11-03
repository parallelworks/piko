package code

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/core/cmd/cli/settings"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

type claudeModelCache struct {
	mu       sync.Mutex
	models   []parallelworks.ModelEntry
	expires  time.Time
	fetch    *claudeModelFetch
	accounts map[string]*claudeModelCache
}

type claudeModelFetch struct {
	done   chan struct{}
	models []parallelworks.ModelEntry
	err    error
}

func (c *claudeModelCache) forAccount(account string) *claudeModelCache {
	if claudecode.AccountName(account) == "default" {
		return c
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accounts == nil {
		c.accounts = map[string]*claudeModelCache{}
	}
	if c.accounts[account] == nil {
		c.accounts[account] = &claudeModelCache{}
	}
	return c.accounts[account]
}
func (c *claudeModelCache) load(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	return c.loadConfig(ctx, refresh, claudecode.Config{})
}
func (c *claudeModelCache) loadConfig(ctx context.Context, refresh bool, cfg claudecode.Config) ([]parallelworks.ModelEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if !refresh && time.Now().Before(c.expires) {
		models := slices.Clone(c.models)
		c.mu.Unlock()
		return models, nil
	}
	if fetch := c.fetch; fetch != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-fetch.done:
			return slices.Clone(fetch.models), fetch.err
		}
	}
	fetch := &claudeModelFetch{done: make(chan struct{})}
	c.fetch = fetch
	c.mu.Unlock()
	catalog, err := claudecode.DiscoverModels(ctx, cfg)
	if err == nil {
		fetch.models = make([]parallelworks.ModelEntry, 0, len(catalog))
		for _, model := range catalog {
			fetch.models = append(fetch.models, parallelworks.ModelEntry{ID: claudeModelPrefix + model.Value, Name: new(cmp.Or(model.DisplayName, model.Value)), OwnedBy: "Claude subscription", ProviderName: new("Claude subscription"), Object: "model", ToolCallingMode: "native", ReasoningEfforts: model.SupportedEffortLevels})
		}
	}
	fetch.err = err
	c.mu.Lock()
	if err == nil {
		c.models, c.expires = fetch.models, time.Now().Add(5*time.Minute)
	}
	c.fetch = nil
	close(fetch.done)
	c.mu.Unlock()
	return slices.Clone(fetch.models), err
}

func (a *Agent) HasLocalModels() bool        { return true }
func (r *ClientRunner) HasLocalModels() bool { return isClaudeModel(r.Model()) }

func (a *Agent) LocalModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	return a.claudeAccountModels(ctx, refresh, a.ClaudeAccount())
}

func (a *Agent) claudeAccountModels(ctx context.Context, refresh bool, account string) ([]parallelworks.ModelEntry, error) {
	if err := requireClaudeCode(ctx, a.currentClient()); err != nil {
		return nil, err
	}
	cfg, err := claudecode.AccountConfig(account, false)
	if err != nil {
		return nil, err
	}
	return a.claudeModels.forAccount(account).loadConfig(ctx, refresh, cfg)
}

func (r *ClientRunner) LocalModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	var models []parallelworks.ModelEntry
	path := "/v1/sessions/" + url.PathEscape(r.SessionId()) + "/models?refresh=" + strconv.FormatBool(refresh)
	if r.SessionId() == "" {
		path = "/v1/claude-code/models?refresh=" + strconv.FormatBool(refresh)
		if !r.Remote() {
			path += "&account=" + url.QueryEscape(r.ClaudeAccount())
		}
	}
	err := r.conn.call(ctx, http.MethodGet, path, nil, &models)
	if daemonRouteMissing(err) {
		return nil, errors.New("the running pw code daemon predates Claude model discovery; restart it with the updated pw binary")
	}
	return models, err
}

func (s *appServer) registerModelRoutes(api huma.API) {
	s.registerInferenceRoutes(api)
	type input struct {
		Id         string `path:"id"`
		Refresh    bool   `query:"refresh"`
		RemoteUser string `header:"X-PW-User"`
		Account    string `query:"account"`
	}
	type output struct {
		Body []parallelworks.ModelEntry
	}
	type catalogInput struct {
		Refresh    bool   `query:"refresh"`
		Account    string `query:"account"`
		RemoteUser string `header:"X-PW-User"`
	}
	huma.Get(api, "/v1/claude-code/models", func(ctx context.Context, in *catalogInput) (*output, error) {
		if err := requireClaudeCode(ctx, s.sdkClient()); err != nil {
			return nil, err
		}
		if in.RemoteUser != "" && !loadRemotePolicy().remoteStart {
			return nil, mapSessionErr(errRemoteStartOff)
		}
		account := in.Account
		if account == "" {
			account = settings.LoadCode().ClaudeAccount
		}
		cfg, err := claudecode.AccountConfig(account, false)
		if err != nil {
			return nil, err
		}
		models, err := s.claudeModels.forAccount(account).loadConfig(ctx, in.Refresh, cfg)
		if err != nil {
			return nil, claudeSignInErr(err)
		}
		return &output{Body: models}, nil
	})

	huma.Get(api, "/v1/sessions/{id}/models", func(ctx context.Context, input *input) (*output, error) {
		ls, err := s.steeredSession(input.Id, input.RemoteUser != "")
		if err != nil {
			return nil, err
		}
		if !ls.agent.HasLocalModels() {
			return nil, invalid(problems.ModelInvalid, "this session uses the platform model catalog")
		}
		ctx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(ls.ctx, cancel)
		defer stop()
		defer cancel()
		account := input.Account
		if account == "" {
			account = ls.agent.ClaudeAccount()
		}
		models, err := ls.agent.claudeAccountModels(ctx, input.Refresh, account)
		if err != nil {
			return nil, claudeSignInErr(err)
		}
		ls.maybeEmitState()
		return &output{Body: models}, nil
	})
}

func (*ClientRunner) UsesUnifiedModelPicker() bool { return true }
func (*Agent) UsesUnifiedModelPicker() bool        { return true }
