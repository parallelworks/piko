package piko

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// claudeCodeDefaultModel is Claude Code's own default. A session holds it only until a turn learns the model it resolves to: one started while Claude Code couldn't say, or one saved before piko named its model.
const claudeCodeDefaultModel = serverapi.ClaudeModelPrefix + "default"

type claudeModelCache struct {
	mu          sync.Mutex
	models      []parallelworks.ModelEntry
	names       map[string]string // replaced whole and never written, so readers share it
	recommended string
	expires     time.Time
	fetch       *claudeModelFetch
	accounts    map[string]*claudeModelCache
}

type claudeModelFetch struct {
	done        chan struct{}
	models      []parallelworks.ModelEntry
	recommended string
	err         error
	abandoned   bool // the request that ran it gave up, which says nothing of Claude Code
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

// loadConfig lists the models a session can switch to, which leaves out Claude Code's default; the cache keeps it for its effort levels.
func (c *claudeModelCache) loadConfig(ctx context.Context, refresh bool, cfg claudecode.Config) ([]parallelworks.ModelEntry, error) {
	models, _, err := c.load(ctx, refresh, false, cfg)
	return slices.DeleteFunc(models, func(model parallelworks.ModelEntry) bool { return model.ID == claudeCodeDefaultModel }), err
}

// load reads the catalog, or joins the fetch already reading it. waited says that this request has waited out another's fetch, so any running now began after this request.
func (c *claudeModelCache) load(ctx context.Context, refresh, waited bool, cfg claudecode.Config) ([]parallelworks.ModelEntry, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	c.mu.Lock()
	if !refresh && time.Now().Before(c.expires) {
		models, recommended := slices.Clone(c.models), c.recommended
		c.mu.Unlock()
		return models, recommended, nil
	}
	if fetch := c.fetch; fetch != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-fetch.done:
			if err := ctx.Err(); err != nil {
				return nil, "", err
			}
			if fetch.abandoned {
				return c.load(ctx, refresh, true, cfg)
			}
			// The account may have signed in after the joined fetch began and before this request.
			if !waited && errors.Is(fetch.err, claudecode.ErrNotSubscribed) {
				return c.load(ctx, refresh, true, cfg)
			}
			return slices.Clone(fetch.models), fetch.recommended, fetch.err
		}
	}
	fetch := &claudeModelFetch{done: make(chan struct{})}
	c.fetch = fetch
	c.mu.Unlock()
	catalog, err := claudecode.DiscoverModels(ctx, cfg)
	if ctxErr := ctx.Err(); ctxErr != nil {
		err, fetch.abandoned = ctxErr, true
	}
	var names map[string]string
	if err == nil {
		catalog = listRecommendedModel(catalog)
		fetch.models = make([]parallelworks.ModelEntry, 0, len(catalog))
		for _, model := range catalog {
			fetch.models = append(fetch.models, parallelworks.ModelEntry{ID: serverapi.ClaudeModelPrefix + model.Value, Name: new(cmp.Or(model.DisplayName, model.Value)), OwnedBy: "Claude subscription", ProviderName: new("Claude subscription"), Object: "model", ToolCallingMode: "native", ReasoningEfforts: model.SupportedEffortLevels})
		}
		names, fetch.recommended = claudeModelNames(catalog), claudeRecommendedModel(catalog)
	}
	fetch.err = err
	c.mu.Lock()
	if err == nil {
		c.models, c.names, c.recommended, c.expires = fetch.models, names, fetch.recommended, time.Now().Add(5*time.Minute)
	}
	c.fetch = nil
	close(fetch.done)
	c.mu.Unlock()
	return slices.Clone(fetch.models), fetch.recommended, err
}

// claudeRecommendedModelTimeout bounds how long a session's start or a turn waits to name Claude Code's default, which it can run on unnamed.
const claudeRecommendedModelTimeout = 25 * time.Second

// recommendedFor is the model Claude Code recommends for account, from the catalog kept for it; empty when Claude Code can't say, as while the account is signed out.
func (c *claudeModelCache) recommendedFor(ctx context.Context, client *parallelworks.Client, account string) string {
	cfg, err := claudeAccountConfig(client, account)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, claudeRecommendedModelTimeout)
	defer cancel()
	_, recommended, err := c.forAccount(account).load(ctx, false, false, cfg)
	if err != nil {
		return ""
	}
	return recommended
}

// claudeRecommendedModel is the listed choice Claude Code's default resolves to, or else the resolved model's own ID,
// which `claude --model` also takes; empty when the catalog doesn't say.
func claudeRecommendedModel(catalog []claudecode.ModelInfo) string {
	i := slices.IndexFunc(catalog, func(model claudecode.ModelInfo) bool { return model.Value == "default" })
	if i < 0 || catalog[i].ResolvedModel == "" {
		return ""
	}
	resolved := catalog[i].ResolvedModel
	for _, model := range catalog {
		if model.Value != "default" && model.ResolvedModel == resolved {
			return serverapi.ClaudeModelPrefix + model.Value
		}
	}
	return serverapi.ClaudeModelPrefix + resolved
}

// listRecommendedModel lists the model Claude Code's default resolves to in the default's place, unless it's already ahead: the web client takes the first model when it switches to a Claude account from another provider.
// One no choice lists takes the default's effort levels, so a session moved onto it keeps them.
func listRecommendedModel(catalog []claudecode.ModelInfo) []claudecode.ModelInfo {
	recommended := strings.TrimPrefix(claudeRecommendedModel(catalog), serverapi.ClaudeModelPrefix)
	if recommended == "" {
		return catalog
	}
	catalog = slices.Clone(catalog)
	index := func(value string) int {
		return slices.IndexFunc(catalog, func(model claudecode.ModelInfo) bool { return model.Value == value })
	}
	model := catalog[index("default")]
	model.Value, model.DisplayName, model.Description = recommended, recommended, ""
	if i := index(recommended); i >= 0 {
		if i < index("default") {
			return catalog
		}
		model = catalog[i]
		catalog = slices.Delete(catalog, i, i+1)
	}
	return slices.Insert(catalog, index("default")+1, model)
}

// refuseClaudeCodeDefault turns away a change to Claude Code's default from any other model.
func refuseClaudeCodeDefault(requested, current string) error {
	if requested == claudeCodeDefaultModel && current != claudeCodeDefaultModel {
		return invalid(problems.ModelInvalid, "%s is Claude Code's default rather than a model, so a session can't switch to it; pick a model from /model", requested)
	}
	return nil
}

// nameClaudeCodeDefault moves a session on Claude Code's default to the model it resolves to, the same model by its name. When Claude Code can't say, as while the account is signed out, the turn runs on its default and the next tries again.
func (a *Agent) nameClaudeCodeDefault(ctx context.Context) {
	if a.Model() != claudeCodeDefaultModel {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, claudeRecommendedModelTimeout)
	defer cancel()
	client, account := a.currentClient(), a.ClaudeAccount()
	// Another request's model list doesn't say that its sign-in check stalled, so the turn waits on the check itself.
	cfg, err := claudeAccountConfig(client, account)
	if err != nil || claudecode.CheckSubscription(ctx, cfg) != nil {
		return
	}
	if model := a.claudeModels.recommendedFor(ctx, client, account); model != "" {
		a.SetModel(model)
	}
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
			account = config.LoadUser().ClaudeAccount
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
