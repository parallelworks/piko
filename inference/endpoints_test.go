package inference

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

func TestRegistryCLIAndCredentialRotation(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("INFERENCE_TEST_TOKEN", "first-secret")
	var token atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	run := func(args ...string) string {
		t.Helper()
		cmd := Command()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		require.NoError(t, cmd.ExecuteContext(t.Context()))
		return out.String()
	}
	run("add", "--url", server.URL+"/v1", "--model", "org/coder", "--api-key-env", "INFERENCE_TEST_TOKEN", "lab")
	keyFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(keyFile, []byte("file-secret\n"), 0o600))
	run("add", "--url", server.URL+"/v1", "--model", "org/coder", "--api-key-file", keyFile, "cluster")
	require.Equal(t, "inference-server/cluster/org/coder\ninference-server/lab/org/coder\n", run("list"))
	path, err := appdirs.ConfigPath(configName)
	require.NoError(t, err)
	stored, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(stored), "secret")
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	request := func(model, want string) {
		t.Helper()
		client, id, err := Resolve(model)
		require.NoError(t, err)
		require.Equal(t, "org/coder", id)
		_, err = client.GetRaw(t.Context(), "/models")
		require.NoError(t, err)
		require.Equal(t, want, token.Load())
	}
	request("inference-server/lab/org/coder", "Bearer first-secret")
	t.Setenv("INFERENCE_TEST_TOKEN", "second-secret")
	request("inference-server/lab/org/coder", "Bearer second-secret")
	request("inference-server/cluster/org/coder", "Bearer file-secret")
	require.NoError(t, os.WriteFile(keyFile, []byte("rotated-secret"), 0o600))
	request("inference-server/cluster/org/coder", "Bearer rotated-secret")
	run("remove", "lab")
	_, _, err = Resolve("inference-server/lab/org/coder")
	require.ErrorContains(t, err, "not configured on this host")
	require.Equal(t, "inference-server/cluster/org/coder\n", run("list"))
}

func TestRegistryRejectsInvalidConfigurationWithoutOverwriting(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	endpoint := Endpoint{URL: "http://localhost:8000/v1", Models: []Model{{ID: "org/model"}}}
	require.NoError(t, Add("lab", endpoint))
	require.Error(t, Add("lab", endpoint))
	for _, model := range []string{"inference-server/missing/model", "inference-server/lab/other", "inference-server/lab/", "inference-server/../model", "inference-server/lab/model\n"} {
		_, _, err := Lookup(model)
		require.Error(t, err, model)
	}
	for _, address := range []string{"/v1", "file:///tmp/api", "https://user:secret@example/v1", "https://example/v1?key=secret", "https://example/v1#secret", "https://example/v1#"} {
		endpoint.URL = address
		err := Add("invalid", endpoint)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "secret")
	}
	path, err := appdirs.ConfigPath(configName)
	require.NoError(t, err)
	broken := []byte(`{"lab":{"url":`)
	require.NoError(t, os.WriteFile(path, broken, 0o600))
	require.Error(t, Remove("lab"))
	stored, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, broken, stored)
}

func TestEndpointDoesNotFollowRedirects(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("INFERENCE_TEST_TOKEN", "secret")
	var requests atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer destination.Close()
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusSeeOther} {
		source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, destination.URL, status)
		}))
		require.NoError(t, Add("lab", Endpoint{URL: source.URL, APIKeyEnv: "INFERENCE_TEST_TOKEN", Models: []Model{{ID: "coder"}}}))
		client, _, err := Resolve("inference-server/lab/coder")
		require.NoError(t, err)
		response, err := client.Stream(t.Context(), http.MethodPost, "/chat/completions", strings.NewReader(`{"messages":[]}`), nil)
		if response != nil {
			require.NoError(t, response.Body.Close())
		}
		require.Error(t, err)
		require.Zero(t, requests.Load())
		require.NoError(t, Remove("lab"))
		source.Close()
	}
}

func TestCredentialSourceFailureNeverBecomesAnonymous(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("MISSING_ENDPOINT_TOKEN", "")
	require.NoError(t, Add("lab", Endpoint{URL: "http://localhost:8000/v1", APIKeyEnv: "MISSING_ENDPOINT_TOKEN", Models: []Model{{ID: "coder"}}}))
	_, _, err := Resolve("inference-server/lab/coder")
	require.ErrorContains(t, err, "not set")
	require.NoError(t, Remove("lab"))
	require.NoError(t, Add("lab", Endpoint{URL: "http://localhost:8000/v1", APIKeyFile: filepath.Join(t.TempDir(), "missing"), Models: []Model{{ID: "coder"}}}))
	_, _, err = Resolve("inference-server/lab/coder")
	require.ErrorContains(t, err, "could not read")
}

func TestRegistryWriteFailurePreservesReferencedKey(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	keyring.MockInit()
	require.NoError(t, AddWithKey("lab", Endpoint{URL: "http://localhost:8000/v1"}, "original-token"))
	configured, err := Load()
	require.NoError(t, err)
	account := configured["lab"].KeychainAccount
	previous := writeRegistry
	t.Cleanup(func() { writeRegistry = previous })
	writeRegistry = func(string, []byte, os.FileMode) error { return os.ErrPermission }
	for _, operation := range []func() error{
		func() error { return Remove("lab") },
		func() error { return SetKey("lab", "replacement-token") },
	} {
		require.ErrorIs(t, operation(), os.ErrPermission)
		configured, err = Load()
		require.NoError(t, err)
		require.Equal(t, account, configured["lab"].KeychainAccount)
		secret, err := keyring.Get(keychainService, account)
		require.NoError(t, err)
		require.Equal(t, "original-token", secret)
	}
}

func TestRemoveReportsCredentialCleanupFailureAfterRemovingProfile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	keyring.MockInitWithError(os.ErrPermission)
	require.NoError(t, Add("lab", Endpoint{URL: "http://localhost:8000/v1", KeychainAccount: "saved-account"}))
	err := Remove("lab")
	require.ErrorContains(t, err, `inference server "lab" removed`)
	require.ErrorContains(t, err, keychainService)
	require.ErrorContains(t, err, "saved-account")
	configured, err := Load()
	require.NoError(t, err)
	require.Empty(t, configured)
}
