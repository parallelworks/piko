package inference

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/gofrs/flock"
	"github.com/google/uuid"
	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/credentialstore"
	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
	"github.com/parallelworks/foundation/fsutil"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/zalando/go-keyring"
)

const Prefix = "inference-server/"
const configName = "inference-servers.json"
const keychainService = "pw-code-inference"

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
var envPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
var errKeychainWrite = errors.New("could not save the inference server token in the OS credential store; use --api-key-env or --api-key-file on this host")
var writeRegistry = fsutil.WriteFileAtomic

type Endpoint struct {
	URL             string           `json:"url"`
	APIKeyEnv       string           `json:"apiKeyEnv,omitempty"`
	APIKeyFile      string           `json:"apiKeyFile,omitempty"`
	KeychainAccount string           `json:"keychainAccount,omitempty"`
	Models          []Model          `json:"models,omitempty"`
	ModelOverrides  map[string]Model `json:"modelOverrides,omitempty"`
}

type Model struct {
	ID                string   `json:"id,omitempty"`
	SupportsTools     *bool    `json:"supportsTools,omitempty"`
	Name              string   `json:"name,omitempty"`
	ContextWindow     *int64   `json:"contextWindow,omitempty"`
	SupportsVision    *bool    `json:"supportsVision,omitempty"`
	SupportsResponses *bool    `json:"supportsResponses,omitempty"`
	ReasoningEfforts  []string `json:"reasoningEfforts,omitempty"`
}

func IsModel(model string) bool { return strings.HasPrefix(model, Prefix) }

func ParseModel(model string) (name, id string, err error) {
	rest, ok := strings.CutPrefix(model, Prefix)
	name, id, found := strings.Cut(rest, "/")
	if !ok || !found || !namePattern.MatchString(name) || !validID(id) {
		return "", "", errors.New("expected inference-server/<name>/<model-id>")
	}
	return name, id, nil
}

func validID(id string) bool {
	return id != "" && len(id) <= 1024 && !strings.ContainsFunc(id, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
}

func Validate(name string, endpoint Endpoint) error {
	if !namePattern.MatchString(name) {
		return errors.New("inference server names must contain 1–64 letters, digits, underscores or hyphens, starting with a letter or digit")
	}
	u, err := url.Parse(endpoint.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(endpoint.URL, "#") || u.Opaque != "" {
		return fmt.Errorf("inference server %q needs an absolute HTTP(S) API base URL without credentials, query or fragment", name)
	}
	if endpoint.APIKeyEnv != "" && !envPattern.MatchString(endpoint.APIKeyEnv) {
		return fmt.Errorf("inference server %q has an invalid apiKeyEnv variable name", name)
	}
	if endpoint.APIKeyFile != "" && !filepath.IsAbs(endpoint.APIKeyFile) {
		return fmt.Errorf("inference server %q needs an absolute apiKeyFile path", name)
	}
	sources := 0
	for _, source := range []string{endpoint.APIKeyEnv, endpoint.APIKeyFile, endpoint.KeychainAccount} {
		if source != "" {
			sources++
		}
	}
	if sources > 1 {
		return fmt.Errorf("inference server %q must choose one credential source", name)
	}
	for id, override := range endpoint.ModelOverrides {
		if !validID(id) || (override.ID != "" && override.ID != id) {
			return fmt.Errorf("inference server %q has an invalid model override ID", name)
		}
		if override.ContextWindow != nil && *override.ContextWindow <= 0 {
			return fmt.Errorf("inference server %q needs a positive contextWindow", name)
		}
	}
	seen := map[string]bool{}
	for _, model := range endpoint.Models {
		if !validID(model.ID) || seen[model.ID] {
			return fmt.Errorf("inference server %q has an invalid or duplicate model ID", name)
		}
		seen[model.ID] = true
		if model.ContextWindow != nil && *model.ContextWindow <= 0 {
			return fmt.Errorf("inference server %q needs a positive contextWindow", name)
		}
	}
	return nil
}

// Load reads only the host user's registry, independently of workspace settings and remote requests.
func Load() (map[string]Endpoint, error) {
	path, err := appdirs.ConfigPath(configName)
	if err != nil {
		return nil, err
	}
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Endpoint{}, nil
	}
	if err != nil {
		return nil, err
	}
	var endpoints map[string]Endpoint
	if err := json.Unmarshal(body, &endpoints); err != nil {
		return nil, errors.New("invalid inference-servers.json; expected an object of named inference servers")
	}
	for name, endpoint := range endpoints {
		if err := Validate(name, endpoint); err != nil {
			return nil, err
		}
	}
	if endpoints == nil {
		endpoints = map[string]Endpoint{}
	}
	return endpoints, nil
}

func Add(name string, endpoint Endpoint) error {
	if err := Validate(name, endpoint); err != nil {
		return err
	}
	return update(func(endpoints map[string]Endpoint) error {
		if _, exists := endpoints[name]; exists {
			return fmt.Errorf("inference server %q already exists; edit inference-servers.json or remove it first", name)
		}
		endpoints[name] = endpoint
		return nil
	})
}

func AddWithKey(name string, endpoint Endpoint, token string) error {
	if err := validToken(token); err != nil {
		return err
	}
	endpoint.KeychainAccount = uuid.NewString()
	if err := Validate(name, endpoint); err != nil {
		return err
	}
	stored := false
	err := update(func(endpoints map[string]Endpoint) error {
		if _, exists := endpoints[name]; exists {
			return fmt.Errorf("inference server %q already exists", name)
		}
		if err := credentialstore.SetNew(keychainService, endpoint.KeychainAccount, token); err != nil {
			return errors.Join(errKeychainWrite, err)
		}
		stored = true
		endpoints[name] = endpoint
		return nil
	})
	if err != nil && stored {
		return errors.Join(err, removeKey(endpoint.KeychainAccount))
	}
	return err
}

func SetKey(name, token string) error {
	if err := validToken(token); err != nil {
		return err
	}
	account := uuid.NewString()
	var previous string
	stored := false
	err := update(func(endpoints map[string]Endpoint) error {
		endpoint, exists := endpoints[name]
		if !exists {
			return fmt.Errorf("inference server %q is not configured on this host", name)
		}
		if err := credentialstore.SetNew(keychainService, account, token); err != nil {
			return errors.Join(errKeychainWrite, err)
		}
		stored = true
		previous, endpoint.KeychainAccount = endpoint.KeychainAccount, account
		endpoint.APIKeyEnv, endpoint.APIKeyFile = "", ""
		endpoints[name] = endpoint
		return nil
	})
	if err != nil {
		if stored {
			return errors.Join(err, removeKey(account))
		}
		return err
	}
	if err := removeKey(previous); err != nil {
		return fmt.Errorf("inference server token updated, but %w", err)
	}
	return nil
}

func validToken(token string) error {
	if token == "" {
		return errors.New("the inference server token is empty")
	}
	if strings.ContainsAny(token, "\r\n") {
		return errors.New("the inference server credential must be a single line")
	}
	return nil
}

func Remove(name string) error {
	var account string
	err := update(func(endpoints map[string]Endpoint) error {
		if _, exists := endpoints[name]; !exists {
			return fmt.Errorf("inference server %q is not configured on this host", name)
		}
		account = endpoints[name].KeychainAccount
		delete(endpoints, name)
		return nil
	})
	if err != nil {
		return err
	}
	if err := removeKey(account); err != nil {
		return fmt.Errorf("inference server %q removed, but %w", name, err)
	}
	return nil
}

func removeKey(account string) error {
	if account == "" {
		return nil
	}
	if err := credentialstore.Delete(keychainService, account); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("could not remove the unused token from the OS credential store; remove service %q, account %q with the host's credential-store tools", keychainService, account)
	}
	return nil
}

func update(mutate func(map[string]Endpoint) error) error {
	path, err := appdirs.ConfigFile(configName)
	if err != nil {
		return err
	}
	lock := flock.New(path + ".lock")
	if err := lock.Lock(); err != nil {
		return err
	}
	defer func() { _ = lock.Unlock() }()
	endpoints, err := Load()
	if err != nil {
		return err
	}
	if err := mutate(endpoints); err != nil {
		return err
	}
	body, err := json.MarshalIndent(endpoints, "", "  ")
	if err != nil {
		return err
	}
	return writeRegistry(path, append(body, '\n'), 0o600)
}

func Models() ([]parallelworks.ModelEntry, error) {
	endpoints, err := Load()
	if err != nil {
		return nil, err
	}
	var models []parallelworks.ModelEntry
	for name, endpoint := range endpoints {
		configured := endpoint.Models
		if len(configured) == 0 {
			for id, override := range endpoint.ModelOverrides {
				override.ID = id
				configured = append(configured, override)
			}
		}
		models = append(models, modelEntries(name, configured, endpoint.ModelOverrides)...)
	}
	slices.SortFunc(models, func(a, b parallelworks.ModelEntry) int { return strings.Compare(a.ID, b.ID) })
	return models, nil
}

func modelEntries(name string, models []Model, overrides map[string]Model) []parallelworks.ModelEntry {
	entries := make([]parallelworks.ModelEntry, 0, len(models))
	for _, model := range models {
		if override, ok := overrides[model.ID]; ok {
			if override.Name != "" {
				model.Name = override.Name
			}
			if override.ContextWindow != nil {
				model.ContextWindow = override.ContextWindow
			}
			if override.SupportsTools != nil {
				model.SupportsTools = override.SupportsTools
			}
			if override.SupportsVision != nil {
				model.SupportsVision = override.SupportsVision
			}
			if override.ReasoningEfforts != nil {
				model.ReasoningEfforts = override.ReasoningEfforts
			}
			if override.SupportsResponses != nil {
				model.SupportsResponses = override.SupportsResponses
			}
		}
		label := model.Name
		if label == "" {
			label = model.ID
		}
		mode := "native"
		if model.SupportsTools != nil && !*model.SupportsTools {
			mode = "none"
		}
		provider := "Inference server: " + name + " (configuration saved on host)"
		entries = append(entries, parallelworks.ModelEntry{
			ID: Prefix + name + "/" + model.ID, Object: "model", Name: new(label),
			OwnedBy: provider, ProviderName: new(provider),
			ContextWindow: model.ContextWindow, SupportsVision: model.SupportsVision,
			SupportsResponses: model.SupportsResponses, ReasoningEfforts: model.ReasoningEfforts,
			ToolCallingMode: mode,
		})
	}
	return entries
}

func Lookup(model string) (Endpoint, string, error) {
	name, id, err := ParseModel(model)
	if err != nil {
		return Endpoint{}, "", err
	}
	endpoints, err := Load()
	if err != nil {
		return Endpoint{}, "", err
	}
	endpoint, ok := endpoints[name]
	if !ok {
		return Endpoint{}, "", fmt.Errorf("inference server %q is not configured on this host", name)
	}
	if len(endpoint.Models) > 0 && !slices.ContainsFunc(endpoint.Models, func(m Model) bool { return m.ID == id }) {
		return Endpoint{}, "", fmt.Errorf("model is not configured for inference server %q on this host", name)
	}
	return endpoint, id, nil
}

func Resolve(model string) (*parallelworks.Client, string, error) {
	endpoint, id, err := Lookup(model)
	if err != nil {
		return nil, "", err
	}
	client, err := endpointClient(endpoint, nil)
	return client, id, err
}

func endpointClient(endpoint Endpoint, transport http.RoundTripper) (*parallelworks.Client, error) {
	var token string
	switch {
	case endpoint.KeychainAccount != "":
		var err error
		token, err = credentialstore.Get(keychainService, endpoint.KeychainAccount)
		if err != nil || token == "" {
			return nil, errors.New("could not read the inference server token from the OS credential store on this host")
		}

	case endpoint.APIKeyEnv != "":
		token, _ = env.Lookup(endpoint.APIKeyEnv)
		if token == "" {
			return nil, fmt.Errorf("inference server credential variable %s is not set in the host daemon's environment", endpoint.APIKeyEnv)
		}
	case endpoint.APIKeyFile != "":
		body, err := os.ReadFile(endpoint.APIKeyFile)
		if err != nil {
			return nil, errors.New("could not read the inference server credential file on this host")
		}
		token = strings.TrimSpace(string(body))
		if token == "" {
			return nil, errors.New("the inference server credential file is empty")
		}
	}
	if strings.ContainsAny(token, "\r\n") {
		return nil, errors.New("the inference server credential must be a single line")
	}
	// Refuse redirects, including same-origin ones, so a response cannot move prompts or credentials to another destination.
	httpClient := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	opts := []parallelworks.ClientOption{parallelworks.WithHTTPClient(httpClient)}
	if token != "" {
		opts = append(opts, parallelworks.WithAuth(&parallelworks.BearerAuth{Token: token}))
	}
	return parallelworks.NewClient(strings.TrimRight(endpoint.URL, "/"), opts...), nil
}
