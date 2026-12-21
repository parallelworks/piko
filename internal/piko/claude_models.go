package piko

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
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

type claudeModelCache struct {
	mu       sync.Mutex
	models   []parallelworks.ModelEntry
	names    map[string]string // replaced whole and never written, so readers share it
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
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if errors.Is(fetch.err, context.Canceled) || errors.Is(fetch.err, context.DeadlineExceeded) {
				return c.loadConfig(ctx, refresh, cfg)
			}
			return slices.Clone(fetch.models), fetch.err
		}
	}
	fetch := &claudeModelFetch{done: make(chan struct{})}
	c.fetch = fetch
	c.mu.Unlock()
	catalog, err := claudecode.DiscoverModels(ctx, cfg)
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
	}
	var names map[string]string
	if err == nil {
		fetch.models = make([]parallelworks.ModelEntry, 0, len(catalog))
		for _, model := range catalog {
			fetch.models = append(fetch.models, parallelworks.ModelEntry{ID: serverapi.ClaudeModelPrefix + model.Value, Name: new(cmp.Or(model.DisplayName, model.Value)), OwnedBy: "Claude subscription", ProviderName: new("Claude subscription"), Object: "model", ToolCallingMode: "native", ReasoningEfforts: model.SupportedEffortLevels})
		}
		names = claudeModelNames(catalog)
	}
	fetch.err = err
	c.mu.Lock()
	if err == nil {
		c.models, c.names, c.expires = fetch.models, names, time.Now().Add(5*time.Minute)
	}
	c.fetch = nil
	close(fetch.done)
	c.mu.Unlock()
	return slices.Clone(fetch.models), err
}

func (c *claudeModelCache) modelNames() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.names
}

// claudeModelNames names each choice as the model list does, except default, which takes the name of the model it resolves to.
func claudeModelNames(catalog []claudecode.ModelInfo) map[string]string {
	names := make(map[string]string, len(catalog))
	byResolved := map[string]string{}
	var defaultResolves string
	for _, model := range catalog {
		name := cmp.Or(model.DisplayName, model.Value)
		names[serverapi.ClaudeModelPrefix+model.Value] = name
		switch {
		case model.Value == "default":
			defaultResolves = model.ResolvedModel
		case model.ResolvedModel != "" && byResolved[model.ResolvedModel] == "":
			byResolved[model.ResolvedModel] = name
		}
	}
	if name := byResolved[defaultResolves]; name != "" {
		names[serverapi.ClaudeModelPrefix+"default"] = name
	}
	return names
}

// modelNames maps model IDs to the names shown in their place; only Claude models have one so far.
func (a *Agent) modelNames() map[string]string {
	return a.claudeModels.forAccount(a.ClaudeAccount()).modelNames()
}

func (a *Agent) modelName(model string) string {
	return cmp.Or(a.modelNames()[model], model)
}

func (a *Agent) HasLocalModels() bool        { return true }
func (r *ClientRunner) HasLocalModels() bool { return serverapi.IsClaudeModel(r.Model()) }

func (a *Agent) LocalModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	return a.claudeAccountModels(ctx, refresh, a.ClaudeAccount())
}

func (a *Agent) claudeAccountModels(ctx context.Context, refresh bool, account string) ([]parallelworks.ModelEntry, error) {
	if err := requireClaudeCode(ctx, a.currentClient()); err != nil {
		return nil, err
	}
	cfg, err := claudeAccountConfig(a.currentClient(), account)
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
		return nil, errors.New("the running piko daemon predates Claude model discovery; restart it with the updated pw binary")
	}
	return models, err
}

func (s *appServer) registerClaudeModelRoutes(api huma.API) {
	type output struct {
		Body []parallelworks.ModelEntry
	}
	type catalogInput struct {
		Refresh    bool   `query:"refresh"`
		Account    string `query:"account"`
		RemoteUser string `header:"X-PW-User"`
	}
	huma.Get(api, "/v1/claude-code/models", func(ctx context.Context, in *catalogInput) (*output, error) {
		client := s.sdkClient()
		if err := requireClaudeCode(ctx, client); err != nil {
			return nil, err
		}
		if in.RemoteUser != "" && !loadRemotePolicy().remoteStart {
			return nil, mapSessionErr(errRemoteStartOff)
		}
		account := in.Account
		if account == "" {
			account = userLevelSettings().ClaudeAccount
		}
		cfg, err := claudeAccountConfig(client, account)
		if err != nil {
			return nil, err
		}
		models, err := s.claudeModels.forAccount(account).loadConfig(ctx, in.Refresh, cfg)
		if err != nil {
			return nil, claudeSignInErr(err)
		}
		return &output{Body: models}, nil
	})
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
