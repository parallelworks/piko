package credentialstore

import (
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

func TestSetNewReportsAndCleansUpWriteAfterTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keyring.MockInit()
		release := make(chan struct{})
		written := false
		result := make(chan error, 1)
		go func() {
			result <- setNew("endpoint-test", "fresh-account", func() error {
				<-release
				written = true
				return keyring.Set("endpoint-test", "fresh-account", "secret")
			})
		}()
		err := <-result
		require.ErrorIs(t, err, errTimeout)
		require.ErrorContains(t, err, "a delayed save may still complete")
		require.ErrorContains(t, err, "endpoint-test")
		require.ErrorContains(t, err, "fresh-account")
		close(release)
		synctest.Wait()
		require.True(t, written)
		_, err = keyring.Get("endpoint-test", "fresh-account")
		require.ErrorIs(t, err, keyring.ErrNotFound)
	})
}

func TestSetNewKeepsSuccessfulWrite(t *testing.T) {
	keyring.MockInit()
	require.NoError(t, SetNew("endpoint-test", "fresh-account", "secret"))
	secret, err := Get("endpoint-test", "fresh-account")
	require.NoError(t, err)
	require.Equal(t, "secret", secret)
	require.NoError(t, Delete("endpoint-test", "fresh-account"))
}
