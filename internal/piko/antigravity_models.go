package piko

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

const antigravityProvider = "Antigravity"

// antigravityModelCaches keeps the models of each account, which every session on this computer shares.
type antigravityModelCaches struct {
	mu       sync.Mutex
	accounts map[string]*antigravityModelCache
}

func (c *antigravityModelCaches) forAccount(name string) *antigravityModelCache {
	key := antigravity.AccountName(name)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accounts == nil {
		c.accounts = map[string]*antigravityModelCache{}
	}
	if c.accounts[key] == nil {
		c.accounts[key] = &antigravityModelCache{account: name}
	}
	return c.accounts[key]
}

// forget drops an account's models, which another login under its name may not offer.
func (c *antigravityModelCaches) forget(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.accounts, func(account string, _ *antigravityModelCache) bool { return sameAccount(account, name) })
}

// antigravityModelCache is the models agy offers one account.
type antigravityModelCache struct {
	account string

	mu     sync.Mutex
	models []parallelworks.ModelEntry
	plan   string
	// defaultModel is the model a new conversation starts on, as agy last showed it, which a session started without a model starts on.
	defaultModel string
	// efforts are the thinking levels conversations showed their models to have, for a model nothing has listed yet.
	efforts map[string][]string
	expires time.Time
	fetch   chan struct{}
	err     error
	// failed is when the last failure stops being the answer, so a picker reopened meanwhile doesn't start agy again.
	failed time.Time
}

var antigravityModels antigravityModelCaches

const antigravityModelTTL = 5 * time.Minute

const antigravityFailureTTL = 15 * time.Second

func (c *antigravityModelCache) load(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	c.mu.Lock()
	if !refresh && time.Now().Before(c.expires) {
		models := slices.Clone(c.models)
		c.mu.Unlock()
		return models, nil
	}
	if !refresh && c.err != nil && time.Now().Before(c.failed) {
		err := c.err
		c.mu.Unlock()
		return nil, err
	}
	fetch := c.fetch
	if fetch == nil {
		fetch = make(chan struct{})
		c.fetch = fetch
		// The listing outlives a caller that stops waiting, so the next finds it done.
		go c.fetchModels(context.WithoutCancel(ctx), fetch)
	}
	c.mu.Unlock()
	select {
	case <-fetch:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	c.mu.Lock()
	err := c.err
	models := slices.Clone(c.models)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return models, nil
}

func (c *antigravityModelCache) fetchModels(ctx context.Context, fetch chan struct{}) {
	models, account, err := discoverAntigravityModels(ctx, c.account)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fetch, c.err = nil, err
	if err == nil {
		c.models, c.plan, c.expires = models, account.Plan, time.Now().Add(antigravityModelTTL)
		c.defaultModel = cmp.Or(account.Model, c.defaultModel)
	} else {
		c.failed = time.Now().Add(antigravityFailureTTL)
	}
	close(fetch)
}

func (a *Agent) antigravityModels() *antigravityModelCache {
	return antigravityModels.forAccount(a.AntigravityAccount())
}

// AntigravityModels lists the models agy offers the session's account, none where agy isn't installed.
func (a *Agent) AntigravityModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	if !antigravityInstalled() {
		return nil, nil
	}
	if err := requireAntigravityPolicy(ctx, a.currentClient()); err != nil {
		return nil, err
	}
	return a.antigravityModels().load(ctx, refresh)
}

// AntigravityModels asks the daemon, which runs agy, for its models; a daemon that predates Antigravity sessions has none.
func (r *ClientRunner) AntigravityModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	var models []parallelworks.ModelEntry
	query := "/antigravity/models?refresh=" + strconv.FormatBool(refresh)
	path := "/v1" + query
	if session := r.SessionId(); r.Remote() && session != "" {
		// The session's account is not this computer's to name, nor its host's preferred one.
		path = "/v1/sessions/" + url.PathEscape(session) + query
	} else if !r.Remote() {
		path += "&account=" + url.QueryEscape(r.AntigravityAccount())
	}
	err := r.conn.call(ctx, http.MethodGet, path, nil, &models)
	if daemonRouteMissing(err) && path != "/v1"+query {
		err = r.conn.call(ctx, http.MethodGet, "/v1"+query, nil, &models)
	}
	if daemonRouteMissing(err) {
		return nil, nil
	}
	return models, err
}

// listedPlan is the account's plan as last listed, without asking agy again.
func (c *antigravityModelCache) listedPlan() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.plan
}

// current is the catalog as last listed until it expires, when a plan changed since may offer other models; nil after.
func (c *antigravityModelCache) current() []parallelworks.ModelEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !time.Now().Before(c.expires) {
		return nil
	}
	return c.models
}

// learnDefault keeps model as agy's default, which a conversation it just started shows.
func (c *antigravityModelCache) learnDefault(model string) {
	if model == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.defaultModel = model
}

func (c *antigravityModelCache) learnEfforts(model string, efforts []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.efforts == nil {
		c.efforts = map[string][]string{}
	}
	c.efforts[model] = efforts
}

// effortsOf is model's thinking levels, nil while neither a listing nor a conversation showed them.
func (c *antigravityModelCache) effortsOf(model string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.models {
		if entry.ID == model {
			return slices.Clone(entry.ReasoningEfforts)
		}
	}
	return slices.Clone(c.efforts[model])
}

// defaultModelID is agy's default model, listing the models to learn it when no new conversation showed it yet; "" when agy shows none.
func (c *antigravityModelCache) defaultModelID(ctx context.Context) (string, error) {
	c.mu.Lock()
	model := c.defaultModel
	c.mu.Unlock()
	if model != "" {
		return model, nil
	}
	if _, err := c.load(ctx, false); err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.defaultModel, nil
}

func discoverAntigravityModels(ctx context.Context, name string) ([]parallelworks.ModelEntry, antigravity.Account, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	dir, err := antigravityScratch()
	if err != nil {
		return nil, antigravity.Account{}, err
	}
	cfg, err := antigravityConfig(name)
	if err != nil {
		return nil, antigravity.Account{}, err
	}
	models, account, err := antigravity.Discover(ctx, dir, cfg)
	if err != nil {
		return nil, antigravity.Account{}, err
	}
	entries := make([]parallelworks.ModelEntry, 0, len(models))
	for _, model := range models {
		entries = append(entries, parallelworks.ModelEntry{
			ID: serverapi.AntigravityModelPrefix + model.ID, Name: new(model.Name), OwnedBy: antigravityProvider,
			ProviderName: new(antigravityProvider), ToolCallingMode: "native", ReasoningEfforts: model.Efforts,
		})
	}
	return entries, account, nil
}

// antigravityUsage is agy's report of a turn's tokens, whose input leaves out the cached tokens piko counts in it.
func antigravityUsage(usage *acp.Usage) *parallelworks.Usage {
	if usage == nil {
		return nil
	}
	cached := deref(usage.CachedReadTokens) + deref(usage.CachedWriteTokens)
	input := usage.InputTokens + cached
	return &parallelworks.Usage{
		PromptTokens: input, CompletionTokens: usage.OutputTokens, TotalTokens: input + usage.OutputTokens,
		PromptTokensDetails: &parallelworks.PromptTokensDetails{CachedTokens: deref(usage.CachedReadTokens)},
	}
}

func deref(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}
