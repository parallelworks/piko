package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

func TestDiscoveryCacheRefreshExpiryAndOverrides(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("DISCOVERY_TEST_TOKEN", "host-secret")
	var requests atomic.Int32
	var payload atomic.Value
	payload.Store(`{"data":[{"id":"org/coder","name":"Server name","url":"https://ignored.invalid","apiKey":"ignored"},{"id":"org/coder"}]}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/deployment/v1/models", r.URL.Path)
		assert.Equal(t, "Bearer host-secret", r.Header.Get("Authorization"))
		assert.Empty(t, r.Header.Get("X-Allocation"))
		requests.Add(1)
		fmt.Fprint(w, payload.Load().(string))
	}))
	defer server.Close()
	require.NoError(t, Add("lab", Endpoint{URL: server.URL + "/deployment/v1", APIKeyEnv: "DISCOVERY_TEST_TOKEN", ModelOverrides: map[string]Model{
		"org/coder": {Name: "Host name", ContextWindow: new(int64(32000)), SupportsTools: new(false), SupportsVision: new(false), SupportsResponses: new(true), ReasoningEfforts: []string{"low", "high"}},
	}}))
	var cache Cache
	catalog, err := cache.Load(t.Context(), false)
	require.NoError(t, err)
	require.NoError(t, catalog.Err())
	require.Len(t, catalog.Models, 1)
	model := catalog.Models[0]
	require.Equal(t, "inference-server/lab/org/coder", model.ID)
	require.Equal(t, "Host name", *model.Name)
	require.Equal(t, int64(32000), *model.ContextWindow)
	require.Equal(t, "none", model.ToolCallingMode)
	require.True(t, *model.SupportsResponses)
	require.False(t, *model.SupportsVision)
	require.Equal(t, []string{"low", "high"}, model.ReasoningEfforts)
	payload.Store(`{"data":[{"id":"new-model"}]}`)
	catalog, err = cache.Load(t.Context(), false)
	require.NoError(t, err)
	require.Equal(t, "inference-server/lab/org/coder", catalog.Models[0].ID)
	require.Equal(t, int32(1), requests.Load())
	catalog, err = cache.Load(t.Context(), true)
	require.NoError(t, err)
	require.Equal(t, "inference-server/lab/new-model", catalog.Models[0].ID)
	require.Equal(t, int32(2), requests.Load())
	for _, entry := range cache.entries {
		entry.mu.Lock()
		entry.expires = time.Now().Add(-time.Second)
		entry.mu.Unlock()
	}
	_, err = cache.Load(t.Context(), false)
	require.NoError(t, err)
	require.Equal(t, int32(3), requests.Load())
	payload.Store(`{"data":[]}`)
	catalog, err = cache.Load(t.Context(), true)
	require.NoError(t, err)
	require.NoError(t, catalog.Err())
	require.Empty(t, catalog.Models, "a successful empty catalog must clear old models")
	configured, _, err := Lookup("inference-server/lab/not-listed")
	require.NoError(t, err, "discovery must not authorize inference requests")
	require.Equal(t, server.URL+"/deployment/v1", configured.URL)
}

func TestDiscoveryFailureKeepsOtherEndpointsAndCachedModels(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var failed atomic.Bool
	unstable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failed.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"upstream-secret https://private.invalid"}`)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"coder"}]}`)
	}))
	defer unstable.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"other"}]}`)
	}))
	defer healthy.Close()
	require.NoError(t, Add("unstable", Endpoint{URL: unstable.URL}))
	require.NoError(t, Add("healthy", Endpoint{URL: healthy.URL}))
	require.NoError(t, Add("manual", Endpoint{URL: "http://unreachable.invalid", Models: []Model{{ID: "fixed"}}}))
	var cache Cache
	catalog, err := cache.Load(t.Context(), false)
	require.NoError(t, err)
	require.NoError(t, catalog.Err())
	require.Len(t, catalog.Models, 3)
	failed.Store(true)
	catalog, err = cache.Load(t.Context(), true)
	require.NoError(t, err)
	require.Len(t, catalog.Models, 3)
	require.Len(t, catalog.Warnings, 1)
	require.Equal(t, "unstable", catalog.Warnings[0].Endpoint)
	require.True(t, catalog.Warnings[0].Stale)
	require.ErrorContains(t, catalog.Err(), "HTTP 401")
	require.NotContains(t, catalog.Err().Error(), "upstream-secret")
	require.NotContains(t, catalog.Err().Error(), "private.invalid")
	require.NoError(t, update(func(endpoints map[string]Endpoint) error {
		endpoint := endpoints["unstable"]
		endpoint.URL = healthy.URL
		endpoints["unstable"] = endpoint
		return nil
	}))
	catalog, err = cache.Load(t.Context(), false)
	require.NoError(t, err)
	require.NoError(t, catalog.Err(), "changing the host URL must invalidate the old cache")
	require.Equal(t, "inference-server/unstable/other", catalog.Models[2].ID)
	client, id, err := Resolve("inference-server/unstable/known-but-not-listed")
	require.NoError(t, err)
	require.NotNil(t, client)
	require.Equal(t, "known-but-not-listed", id)
}

func TestDiscoverySharesConcurrentFetchAndHonorsCancellation(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		once.Do(func() { close(started) })
		select {
		case <-release:
			fmt.Fprint(w, `{"data":[{"id":"coder"}]}`)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	require.NoError(t, Add("lab", Endpoint{URL: server.URL}))
	var cache Cache
	leader := make(chan error, 1)
	go func() {
		catalog, err := cache.Load(t.Context(), false)
		leader <- errors.Join(err, catalog.Err())
	}()
	<-started
	waitCtx, cancel := context.WithCancel(t.Context())
	waiter := make(chan error, 1)
	go func() { _, err := cache.Load(waitCtx, true); waiter <- err }()
	cancel()
	require.ErrorIs(t, <-waiter, context.Canceled)
	var group sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		group.Go(func() {
			catalog, err := cache.Load(t.Context(), false)
			errs <- errors.Join(err, catalog.Err())
		})
	}
	close(release)
	require.NoError(t, <-leader)
	group.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, int32(1), requests.Load())
}

func TestDiscoveryRefusesRedirectsAndMalformedCatalogs(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var received atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { received.Add(1) }))
	defer other.Close()
	var payload atomic.Value
	payload.Store("redirect")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := payload.Load().(string)
		if body == "redirect" {
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer server.Close()
	require.NoError(t, Add("lab", Endpoint{URL: server.URL}))
	var cache Cache
	for _, body := range []string{"redirect", `{}`, `{"data":null}`, `{"data":[{"id":"bad\nmodel"}]}`, `{"data":[{"id":"bad\u202emodel"}]}`, strings.Repeat("x", maxCatalogBytes+1)} {
		payload.Store(body)
		catalog, err := cache.Load(t.Context(), true)
		require.NoError(t, err)
		require.Error(t, catalog.Err())
		require.Empty(t, catalog.Models)
	}
	require.Zero(t, received.Load(), "discovery followed an endpoint-controlled destination")
}

func TestEndpointKeychainCredentialsNeverEnterTheRegistryOrCatalog(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	keyring.MockInit()
	var token atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token.Store(r.Header.Get("Authorization"))
		fmt.Fprint(w, `{"data":[{"id":"coder"}]}`)
	}))
	defer server.Close()
	require.NoError(t, AddWithKey("lab", Endpoint{URL: server.URL}, "keychain-secret"))
	configured, err := Load()
	require.NoError(t, err)
	account := configured["lab"].KeychainAccount
	require.NotEmpty(t, account)
	path, err := appdirs.ConfigPath(configName)
	require.NoError(t, err)
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(body), "keychain-secret")
	var cache Cache
	catalog, err := cache.Load(t.Context(), false)
	require.NoError(t, err)
	require.NoError(t, catalog.Err())
	require.Equal(t, "Bearer keychain-secret", token.Load())
	wire, err := json.Marshal(catalog)
	require.NoError(t, err)
	require.NotContains(t, string(wire), account)
	require.NotContains(t, string(wire), "keychain-secret")
	require.NoError(t, SetKey("lab", "rotated-secret"))
	configured, err = Load()
	require.NoError(t, err)
	rotatedAccount := configured["lab"].KeychainAccount
	require.NotEqual(t, account, rotatedAccount)
	_, err = keyring.Get(keychainService, account)
	require.ErrorIs(t, err, keyring.ErrNotFound)
	client, _, err := Resolve("inference-server/lab/coder")
	require.NoError(t, err)
	_, err = client.GetRaw(t.Context(), "/models")
	require.NoError(t, err)
	require.Equal(t, "Bearer rotated-secret", token.Load())
	require.NoError(t, Remove("lab"))
	_, err = keyring.Get(keychainService, rotatedAccount)
	require.ErrorIs(t, err, keyring.ErrNotFound)
	require.NoError(t, Add("headless", Endpoint{URL: server.URL, APIKeyEnv: "OLD_CREDENTIAL_SOURCE"}))
	require.NoError(t, SetKey("headless", "stored-after-migration"))
	configured, err = Load()
	require.NoError(t, err)
	require.Empty(t, configured["headless"].APIKeyEnv)
	require.NotEmpty(t, configured["headless"].KeychainAccount)
	require.NoError(t, Remove("headless"))
}

type catalogRoundTripFunc func(*http.Request) (*http.Response, error)

func (f catalogRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type trackedCatalogBody struct {
	*strings.Reader
	closed bool
}

func (b *trackedCatalogBody) Close() error { b.closed = true; return nil }

func TestDiscoveryCapsErrorBodiesBeforeSDKDecoding(t *testing.T) {
	body := &trackedCatalogBody{Reader: strings.NewReader(strings.Repeat("x", 2*maxCatalogBytes))}
	transport := catalogTransport{catalogRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusBadGateway, Body: body, Header: make(http.Header)}, nil
	})}
	client, err := endpointClient(Endpoint{URL: "http://endpoint.invalid/v1"}, transport)
	require.NoError(t, err)
	response, err := client.Stream(t.Context(), http.MethodGet, "/models", nil, nil)
	if response != nil {
		require.NoError(t, response.Body.Close())
	}
	var apiErr *parallelworks.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Len(t, apiErr.Body, maxCatalogBytes+1)
	require.Equal(t, maxCatalogBytes-1, body.Len(), "SDK error handling read beyond the catalog limit")
	require.True(t, body.closed)
}

func TestUnavailableKeychainFailsWithoutSavingPlaintext(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	keyring.MockInitWithError(errors.New("keyring locked"))
	require.ErrorContains(t, AddWithKey("lab", Endpoint{URL: "http://localhost:8000/v1"}, "private-token"), "OS credential store")
	configured, err := Load()
	require.NoError(t, err)
	require.Empty(t, configured)
	require.NoError(t, Add("lab", Endpoint{URL: "http://localhost:8000/v1", KeychainAccount: "unavailable"}))
	_, _, err = Resolve("inference-server/lab/coder")
	require.ErrorContains(t, err, "OS credential store")
	t.Setenv("HEADLESS_CREDENTIAL", "explicit-env-secret")
	require.NoError(t, Add("headless", Endpoint{URL: "http://localhost:8000/v1", APIKeyEnv: "HEADLESS_CREDENTIAL"}))
	client, _, err := Resolve("inference-server/headless/coder")
	require.NoError(t, err)
	headers, err := client.AuthHeader()
	require.NoError(t, err)
	require.Equal(t, "Bearer explicit-env-secret", headers.Get("Authorization"))
}
