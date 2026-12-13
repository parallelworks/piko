package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

const catalogLifetime = 5 * time.Minute
const catalogRetry = 15 * time.Second
const discoveryTimeout = 5 * time.Second
const maxCatalogBytes = 4 << 20
const maxCatalogModels = 10000

type Catalog struct {
	Models   []parallelworks.ModelEntry `json:"models"`
	Warnings []CatalogWarning           `json:"warnings,omitempty"`
}

type CatalogWarning struct {
	Endpoint string `json:"endpoint"`
	Message  string `json:"message"`
	Stale    bool   `json:"stale,omitempty"`
}

func (c Catalog) Err() error {
	var errs []error
	for _, warning := range c.Warnings {
		message := warning.Endpoint + ": " + warning.Message
		if warning.Stale {
			message += " (showing cached models)"
		}
		errs = append(errs, errors.New(message))
	}
	return errors.Join(errs...)
}

type catalogKey struct {
	config, name, url, keyEnv, keyFile, keychain string
}

type Cache struct {
	mu      sync.Mutex
	entries map[catalogKey]*catalogEntry
}

type catalogEntry struct {
	mu      sync.Mutex
	models  []Model
	expires time.Time
	err     error
	fetch   *catalogFetch
}

type catalogFetch struct {
	done   chan struct{}
	models []Model
	err    error
}

var DefaultCache Cache

func (c *Cache) Load(ctx context.Context, refresh bool) (Catalog, error) {
	endpoints, err := Load()
	if err != nil {
		return Catalog{}, err
	}
	config, err := appdirs.ConfigPath(configName)
	if err != nil {
		return Catalog{}, err
	}
	names := make([]string, 0, len(endpoints))
	for name := range endpoints {
		names = append(names, name)
	}
	slices.Sort(names)
	type result struct {
		models []parallelworks.ModelEntry
		err    error
	}
	results := make([]result, len(names))
	var group sync.WaitGroup
	slots := make(chan struct{}, 4)
	active := map[catalogKey]bool{}
	for i, name := range names {
		endpoint := endpoints[name]
		if len(endpoint.Models) > 0 {
			results[i].models = modelEntries(name, endpoint.Models, endpoint.ModelOverrides)
			continue
		}
		key := catalogKey{config, name, endpoint.URL, endpoint.APIKeyEnv, endpoint.APIKeyFile, endpoint.KeychainAccount}
		active[key] = true
		c.mu.Lock()
		if c.entries == nil {
			c.entries = map[catalogKey]*catalogEntry{}
		}
		entry := c.entries[key]
		if entry == nil {
			entry = &catalogEntry{}
			c.entries[key] = entry
		}
		c.mu.Unlock()
		group.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				results[i].err = ctx.Err()
				return
			}
			models, err := entry.load(ctx, endpoint, refresh)
			results[i] = result{models: modelEntries(name, models, endpoint.ModelOverrides), err: err}
		})
	}
	c.mu.Lock()
	for key := range c.entries {
		if key.config == config && !active[key] {
			delete(c.entries, key)
		}
	}
	c.mu.Unlock()
	group.Wait()
	if err := ctx.Err(); err != nil {
		return Catalog{}, err
	}
	catalog := Catalog{Models: []parallelworks.ModelEntry{}}
	for i, result := range results {
		catalog.Models = append(catalog.Models, result.models...)
		if result.err != nil {
			catalog.Warnings = append(catalog.Warnings, CatalogWarning{Endpoint: names[i], Message: result.err.Error(), Stale: len(result.models) > 0})
		}
	}
	slices.SortFunc(catalog.Models, func(a, b parallelworks.ModelEntry) int { return strings.Compare(a.ID, b.ID) })
	return catalog, nil
}

func (c *catalogEntry) load(ctx context.Context, endpoint Endpoint, refresh bool) ([]Model, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if !refresh && time.Now().Before(c.expires) {
		models, err := slices.Clone(c.models), c.err
		c.mu.Unlock()
		return models, err
	}
	if fetch := c.fetch; fetch != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-fetch.done:
			if (errors.Is(fetch.err, context.Canceled) || errors.Is(fetch.err, context.DeadlineExceeded)) && ctx.Err() == nil {
				return c.load(ctx, endpoint, refresh)
			}
			return slices.Clone(fetch.models), fetch.err
		}
	}
	fetch := &catalogFetch{done: make(chan struct{})}
	c.fetch = fetch
	c.mu.Unlock()
	models, err := fetchModels(ctx, endpoint)
	c.mu.Lock()
	if ctx.Err() == nil {
		c.err = err
		if err == nil {
			c.models, c.expires = models, time.Now().Add(catalogLifetime)
		} else {
			c.expires = time.Now().Add(catalogRetry)
		}
	} else {
		err = ctx.Err()
	}
	fetch.models, fetch.err = slices.Clone(c.models), err
	c.fetch = nil
	close(fetch.done)
	c.mu.Unlock()
	return slices.Clone(fetch.models), err
}

type catalogTransport struct{ http.RoundTripper }

type catalogBody struct {
	io.Reader
	io.Closer
}

func (t catalogTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.RoundTripper.RoundTrip(request)
	if err == nil {
		// SDK errors read the body before returning, so cap every status at the transport.
		response.Body = catalogBody{Reader: io.LimitReader(response.Body, maxCatalogBytes+1), Closer: response.Body}
	}
	return response, err
}

func fetchModels(ctx context.Context, endpoint Endpoint) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	client, err := endpointClient(endpoint, catalogTransport{http.DefaultTransport})
	if err != nil {
		return nil, errors.New("inference server credential is unavailable on the session host")
	}
	response, err := client.Stream(ctx, http.MethodGet, "/models", nil, map[string]string{"Accept": "application/json"})
	if err != nil {
		if apiErr, ok := errors.AsType[*parallelworks.APIError](err); ok {
			return nil, fmt.Errorf("model discovery failed (HTTP %d)", apiErr.StatusCode)
		}
		return nil, errors.New("model discovery request failed")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxCatalogBytes+1))
	if err != nil || len(body) > maxCatalogBytes {
		return nil, errors.New("could not read the model catalog or it exceeds 4 MiB")
	}
	var payload struct {
		Data *[]struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Data == nil || len(*payload.Data) > maxCatalogModels {
		return nil, errors.New("invalid model catalog; expected a data array of model IDs")
	}
	models := make([]Model, 0, len(*payload.Data))
	seen := map[string]bool{}
	for _, item := range *payload.Data {
		if !validID(item.ID) {
			return nil, errors.New("the model catalog contains an invalid model ID")
		}
		if !seen[item.ID] {
			models = append(models, Model{ID: item.ID, Name: item.Name})
			seen[item.ID] = true
		}
	}
	return models, nil
}
