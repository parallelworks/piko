package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/parallelworks/piko/host"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

type loginPrompt struct {
	strings.Builder
	browser host.BrowserPrompt
	device  host.DeviceCodePrompt
}

func (p *loginPrompt) BrowserURL(b host.BrowserPrompt)    { p.browser = b }
func (p *loginPrompt) DeviceCode(d host.DeviceCodePrompt) { p.device = d }

const discovery = `{
	"issuer":"https://platform.test/api/oidc",
	"authorization_endpoint":"https://platform.test/authorize",
	"device_authorization_endpoint":"https://platform.test/device",
	"token_endpoint":"https://platform.test/token",
	"revocation_endpoint":"https://platform.test/revoke",
	"code_challenge_methods_supported":["S256"]}`

func TestStandaloneDeviceSignIn(t *testing.T) {
	for _, store := range []string{"file", "keychain"} {
		t.Run(store, func(t *testing.T) {
			p := testPlatform(t)
			t.Setenv("SSH_CONNECTION", "remote")
			if store == "keychain" {
				keyring.MockInit()
				p.keychain = osKeychain{}
			}
			savePlatformIdentity(t, "prior", parallelworks.Identity{ApiKey: "prior", Server: "platform.test"})
			prior := resolvedPlatformClient(t, p)
			defer p.Reset()
			synctest.Test(t, func(t *testing.T) {
				var prompt loginPrompt
				p.transport = platformRoundTrip(func(r *http.Request) (*http.Response, error) {
					require.Equal(t, "platform.test", r.URL.Host)
					switch r.URL.Path {
					case "/api/oidc/.well-known/openid-configuration":
						return platformResponse(200, discovery), nil
					case "/device":
						return platformResponse(200, `{"verification_uri":"https://platform.test/code","user_code":"BCDF-GHJK","device_code":"private","expires_in":20,"interval":1}`), nil
					case "/token":
						require.Equal(t, "private", r.PostFormValue("device_code"))
						return platformResponse(200, `{"access_token":"pwoa_new","token_type":"Bearer","expires_in":3600,"refresh_token":"refresh-private"}`), nil
					case "/api/auth/whoami":
						require.Equal(t, "Bearer pwoa_new", r.Header.Get("Authorization"))
						return platformResponse(200, `"user:ada"`), nil
					case "/api/auth/whoami/organization":
						return platformResponse(200, `"acme"`), nil
					}
					t.Fatalf("unexpected request to %s", r.URL.Path)
					return nil, nil
				})
				who, err := p.SignIn(t.Context(), &prompt)
				require.NoError(t, err)
				require.Equal(t, "ada", who)
				require.Empty(t, prompt.browser)
				require.Equal(t, host.DeviceCodePrompt{Host: "platform.test", VerificationUri: "https://platform.test/code", UserCode: "BCDF-GHJK"}, prompt.device)
				require.NotContains(t, prompt.String(), "private")
				require.Equal(t, store == "file", strings.Contains(prompt.String(), "plain text"))
				client := resolvedPlatformClient(t, p)
				require.NotSame(t, prior, client)
				id, _, err := p.resolve()
				require.NoError(t, err)
				require.Equal(t, store == "file", strings.Contains(string(id.OAuth), "refresh-private"))
				require.Equal(t, store == "keychain", strings.Contains(string(id.OAuth), "keychainAccount"))
				server, _, token, err := p.TunnelCredential()
				require.NoError(t, err)
				require.Equal(t, "platform.test", server)
				value, err := token(t.Context())
				require.NoError(t, err)
				require.Equal(t, "pwoa_new", value)
			})
		})
	}
}

func TestStandaloneSignInErrors(t *testing.T) {
	p := testPlatform(t)
	var prompt loginPrompt
	_, err := p.SignIn(t.Context(), &prompt)
	require.ErrorIs(t, err, host.ErrPasteSignIn)
	t.Setenv("SSH_TTY", "remote")
	*p.platformHost = "platform.test"
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{404, "", host.ErrPasteSignIn},
		{403, "", host.ErrPasteSignIn},
		{400, `{"error":"unauthorized_client","error_uri":"/problems/activate/first_party_sign_in_disabled"}`, host.ErrPasteSignIn},
		{400, `{"error":"access_denied"}`, host.ErrSignInCancelled},
		{400, `{"error":"expired_token"}`, host.ErrSignInCodeExpired},
	} {
		p.transport = platformRoundTrip(func(r *http.Request) (*http.Response, error) {
			if tc.status == 400 && r.URL.Path != "/device" {
				return platformResponse(200, discovery), nil
			}
			return platformResponse(tc.status, tc.body), nil
		})
		_, err := p.SignIn(t.Context(), &prompt)
		require.ErrorIs(t, err, tc.want)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = p.SignIn(ctx, &prompt)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, prompt.device)
	require.Empty(t, prompt.browser)
}

func TestStandaloneSaveChecksThePastedIdentity(t *testing.T) {
	p := testPlatform(t)
	*p.platformHost = "platform.test"
	t.Setenv("PW_API_KEY", "pwoa_other")
	key := "pwcd_example.credential"
	p.transport = platformRoundTrip(func(r *http.Request) (*http.Response, error) {
		username, _, ok := r.BasicAuth()
		require.True(t, ok)
		require.Equal(t, key, username)
		if r.URL.Path == "/api/auth/whoami" {
			return platformResponse(200, `"user:ada"`), nil
		}
		require.Equal(t, "/api/auth/whoami/organization", r.URL.Path)
		return platformResponse(200, `"acme"`), nil
	})
	who, err := p.Save(t.Context(), " "+key+"\n", nil)
	require.NoError(t, err)
	require.Equal(t, "ada", who)
	require.False(t, p.Resolves(key))
	t.Setenv("PW_API_KEY", "")
	require.True(t, p.Resolves(key))
	id, _, err := p.resolve()
	require.NoError(t, err)
	require.Equal(t, "user:ada@platform.test", id.CanonicalName)
	require.Equal(t, key, id.ApiKey)
	require.Empty(t, id.Token)
	require.Empty(t, id.OAuth)
	p.transport = platformRoundTrip(func(r *http.Request) (*http.Response, error) {
		return platformResponse(401, `"pwoa_invalid"`), nil
	})
	_, err = p.Save(t.Context(), "pwoa_invalid", nil)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "pwoa_invalid")
	require.True(t, p.Resolves(key))
	p.transport = platformRoundTrip(func(*http.Request) (*http.Response, error) {
		resp := platformResponse(200, "<html>Sign in</html>")
		resp.Header.Set("Content-Type", "text/html; charset=utf-8")
		return resp, nil
	})
	_, err = p.Save(t.Context(), "pwoa_unverified", nil)
	require.Error(t, err)
	require.True(t, p.Resolves(key))
	*p.platformHost = "http://platform.test"
	p.transport = platformRoundTrip(func(*http.Request) (*http.Response, error) { t.Fatal("sent credential in cleartext"); return nil, nil })
	_, err = p.Save(t.Context(), key, nil)
	require.ErrorContains(t, err, "HTTPS")
}
