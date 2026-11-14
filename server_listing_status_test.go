package code

import (
	"net/http"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/require"
)

func TestARemoteListingCarriesTheDaemonsStatus(t *testing.T) {
	_, local := newTestServer(t)
	remote := newTestRemoteBridge(t, local)
	listed := func(base string) http.Header {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/v1/sessions", nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		return resp.Header
	}

	sent, ok := serverapi.DecodeStatusHeader(listed(remote.URL).Get(serverapi.StatusHeader))
	require.True(t, ok, "a remote listing carries the daemon's status")
	require.Equal(t, getJSON[serverapi.Status](t, remote.URL+"/v1/status"), sent)
	require.NotEmpty(t, sent.Version)

	// A window on this machine has no tunnel to spare a round trip on.
	require.Empty(t, listed(local.URL).Values(serverapi.StatusHeader))
}

func TestAStatusHeaderThatHoldsNoStatusIsNotOne(t *testing.T) {
	for _, value := range []string{"", "not base64!", "bm90IGpzb24="} {
		_, ok := serverapi.DecodeStatusHeader(value)
		require.False(t, ok, "%q", value)
	}
	status := serverapi.Status{Version: "v1", Hostname: "login1", RemoteStart: true, PermissionModes: []string{"auto"}}
	held, ok := serverapi.DecodeStatusHeader(serverapi.EncodeStatusHeader(status))
	require.True(t, ok)
	require.Equal(t, status, held)
}
