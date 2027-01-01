package inference

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/stretchr/testify/require"
)

// Discovery keeps the context window a server reports for each model, by
// any of the names servers give it, at the top of the model's entry or in
// its model_info or limits object; a model that reports none, or nothing
// usable, stays unknown, and a configured override still wins. A
// model_info or limits that is not an object (a list, a string, null)
// leaves that model's window unknown, and the server keeps its list.
func TestDiscoveryReadsReportedContextWindows(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[
			{"id":"a","context_window":1000000},
			{"id":"b","max_model_len":131072},
			{"id":"c","context_length":"262144"},
			{"id":"d","max_context_length":200000},
			{"id":"e","max_input_tokens":1048576},
			{"id":"f","model_info":{"max_input_tokens":400000}},
			{"id":"g","limits":{"context_length":32768}},
			{"id":"h"},
			{"id":"i","context_length":0},
			{"id":"j","context_length":"lots"},
			{"id":"k","context_window":1.5},
			{"id":"l","context_window":1000000,"max_model_len":8192},
			{"id":"m","context_window":1000000},
			{"id":"n","model_info":[]},
			{"id":"o","model_info":"x"},
			{"id":"p","model_info":null},
			{"id":"q","limits":[]},
			{"id":"r","limits":"x"},
			{"id":"s","limits":null},
			{"id":"t","model_info":[1],"limits":{"context_length":65536}}
		]}`)
	}))
	defer server.Close()
	require.NoError(t, Add("gw", Endpoint{URL: server.URL + "/v1", ModelOverrides: map[string]Model{"m": {ContextWindow: new(int64(500000))}}}))
	var cache Cache
	catalog, err := cache.Load(t.Context(), false)
	require.NoError(t, err)
	require.NoError(t, catalog.Err())
	require.Len(t, catalog.Models, 20)
	got := map[string]int64{}
	for _, model := range catalog.Models {
		if model.ContextWindow != nil {
			got[model.ID] = *model.ContextWindow
		}
	}
	require.Equal(t, map[string]int64{
		"inference-server/gw/a": 1000000, "inference-server/gw/b": 131072, "inference-server/gw/c": 262144,
		"inference-server/gw/d": 200000, "inference-server/gw/e": 1048576, "inference-server/gw/f": 400000,
		"inference-server/gw/g": 32768, "inference-server/gw/l": 1000000, "inference-server/gw/m": 500000,
		"inference-server/gw/t": 65536,
	}, got)
}

// A single-model llama-server reports no window at the top of its entry:
// its meta object has n_ctx, the window its slots take, and n_ctx_train,
// the model's trained maximum, which is larger than the server takes. Only
// meta's n_ctx is read; 0 there (a model asleep or not loaded) is unknown.
func TestDiscoveryReadsALlamaServersSlotWindow(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"models":[{"name":"one.gguf","model":"one.gguf"}],"object":"list","data":[
			{"id":"one.gguf","object":"model","created":1766800000,"owned_by":"llamacpp",
			 "meta":{"vocab_type":2,"n_vocab":151936,"n_ctx":4096,"n_ctx_train":131072,"n_embd":2048,"n_params":1720574976,"size":1104814080}},
			{"id":"trained-only","meta":{"n_ctx_train":131072}},
			{"id":"asleep","meta":{"n_ctx":0,"n_ctx_train":131072}},
			{"id":"other-name","meta":{"context_length":8192}},
			{"id":"not-an-object","meta":[4096]},
			{"id":"top-wins","context_length":32768,"meta":{"n_ctx":4096}}
		]}`)
	}))
	defer server.Close()
	require.NoError(t, Add("llama", Endpoint{URL: server.URL + "/v1"}))
	var cache Cache
	catalog, err := cache.Load(t.Context(), false)
	require.NoError(t, err)
	require.NoError(t, catalog.Err())
	require.Len(t, catalog.Models, 6)
	got := map[string]int64{}
	for _, model := range catalog.Models {
		if model.ContextWindow != nil {
			got[model.ID] = *model.ContextWindow
		}
	}
	require.Equal(t, map[string]int64{
		"inference-server/llama/one.gguf": 4096, "inference-server/llama/top-wins": 32768,
	}, got)
}

// add --context-window MODEL=TOKENS saves the window as the model's
// override, beside discovery or a fixed list; a malformed value saves
// nothing.
func TestAddTakesContextWindows(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	run := func(args ...string) error {
		cmd := Command()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs(args)
		return cmd.ExecuteContext(t.Context())
	}
	require.NoError(t, run("add", "--url", "https://gw.example/v1", "--context-window", "org/big=1000000", "--context-window", "small=32768", "gw"))
	endpoints, err := Load()
	require.NoError(t, err)
	require.Equal(t, int64(1000000), *endpoints["gw"].ModelOverrides["org/big"].ContextWindow)
	require.Equal(t, int64(32768), *endpoints["gw"].ModelOverrides["small"].ContextWindow)
	models, err := Models()
	require.NoError(t, err)
	require.Len(t, models, 2)

	for _, bad := range []string{"big", "big=", "=5", "big=0", "big=-1", "big=1.5", "big=lots"} {
		require.Error(t, run("add", "--url", "https://gw.example/v1", "--context-window", bad, "bad"), bad)
	}
	require.Error(t, run("add", "--url", "https://gw.example/v1", "--context-window", "a=1", "--context-window", "a=2", "bad"))
	path, err := appdirs.ConfigPath(configName)
	require.NoError(t, err)
	stored, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(stored), `"bad"`)
}
