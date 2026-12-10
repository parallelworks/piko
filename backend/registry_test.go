package backend_test

import (
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/backend"
	"github.com/parallelworks/core/cmd/cli/cmd/code/backend/backendtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegistryForModel(t *testing.T) {
	fallback := backendtest.Prefix("fallback", "never/")
	a := backendtest.Prefix("a", "a/")
	b := backendtest.Prefix("b", "b/")
	r, err := backend.NewRegistry(fallback, a, b)
	require.NoError(t, err)

	assert.Equal(t, a, r.ForModel("a/model"))
	assert.Equal(t, b, r.ForModel("b/model"))
	assert.Equal(t, fallback, r.ForModel("owner:provider/model"), "a model no other backend owns runs on the fallback")
	assert.Equal(t, fallback, r.ForModel(""))
}

func TestRegistryFirstOwnerWins(t *testing.T) {
	broad := backendtest.Prefix("broad", "x")
	narrow := backendtest.Prefix("narrow", "x/")
	r, err := backend.NewRegistry(backendtest.Prefix("fallback", ""), broad, narrow)
	require.NoError(t, err)

	assert.Equal(t, broad, r.ForModel("x/model"))
}

func TestRegistryForName(t *testing.T) {
	fallback := backendtest.Prefix("fallback", "")
	other := backendtest.Prefix("other", "o/")
	r, err := backend.NewRegistry(fallback, other)
	require.NoError(t, err)

	got, ok := r.ForName("fallback")
	assert.True(t, ok)
	assert.Equal(t, fallback, got)
	got, ok = r.ForName("other")
	assert.True(t, ok)
	assert.Equal(t, other, got)
	_, ok = r.ForName("missing")
	assert.False(t, ok)
	_, ok = r.ForName("")
	assert.False(t, ok)
}

func TestRegistryNamesStartWithFallback(t *testing.T) {
	r, err := backend.NewRegistry(backendtest.Prefix("fallback", ""), backendtest.Prefix("b", "b/"), backendtest.Prefix("a", "a/"))
	require.NoError(t, err)

	assert.Equal(t, []string{"fallback", "b", "a"}, r.Names())
}

func TestNewRegistryRefusesAmbiguousBackends(t *testing.T) {
	ok := backendtest.Prefix("ok", "ok/")
	for name, backends := range map[string][]backend.Backend{
		"nil fallback":                     {nil, ok},
		"nil other":                        {ok, nil},
		"empty name":                       {ok, backendtest.Prefix("", "e/")},
		"duplicate of the fallback":        {ok, backendtest.Prefix("ok", "other/")},
		"duplicate between other backends": {ok, backendtest.Prefix("x", "x/"), backendtest.Prefix("x", "y/")},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := backend.NewRegistry(backends[0], backends[1:]...)
			require.Error(t, err)
			assert.Nil(t, r)
		})
	}
}
