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
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

type claudeModelCache struct {
	mu      sync.Mutex
	models  []parallelworks.ModelEntry
	expires time.Time
	fetch   *claudeModelFetch
}

type claudeModelFetch struct {
	done   chan struct{}
	models []parallelworks.ModelEntry
	err    error
}

func (c *claudeModelCache) load(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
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
	catalog, err := claudecode.DiscoverModels(ctx, claudecode.Config{})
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

func (a *Agent) HasLocalModels() bool        { return isClaudeModel(a.Model()) }
func (r *ClientRunner) HasLocalModels() bool { return isClaudeModel(r.Model()) }

func (a *Agent) LocalModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	return a.claudeModels.load(ctx, refresh)
}

func (r *ClientRunner) LocalModels(ctx context.Context, refresh bool) ([]parallelworks.ModelEntry, error) {
	var models []parallelworks.ModelEntry
	err := r.conn.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(r.SessionId())+"/models?refresh="+strconv.FormatBool(refresh), nil, &models)
	if daemonRouteMissing(err) {
		return nil, errors.New("the running pw code daemon predates Claude model discovery; restart it with the updated pw binary")
	}
	return models, err
}

func (s *appServer) registerModelRoutes(api huma.API) {
	type input struct {
		Id      string `path:"id"`
		Refresh bool   `query:"refresh"`
	}
	type output struct {
		Body []parallelworks.ModelEntry
	}
	huma.Get(api, "/v1/sessions/{id}/models", func(ctx context.Context, input *input) (*output, error) {
		ls, err := s.liveOnly(input.Id)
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
		models, err := ls.agent.LocalModels(ctx, input.Refresh)
		if err != nil {
			return nil, err
		}
		ls.maybeEmitState()
		return &output{Body: models}, nil
	})
}
