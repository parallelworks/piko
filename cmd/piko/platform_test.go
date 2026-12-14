package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/piko/host"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

type platformRoundTrip func(*http.Request) (*http.Response, error)

func (f platformRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func platformResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func testPlatform(t *testing.T) *platform {
	t.Helper()
	home := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "PW_CREDENTIALS_DIR"} {
		t.Setenv(name, home)
	}
	for _, name := range []string{"SUDO_USER", "PW_CONTEXT", "PW_PLATFORM_HOST", "PW_API_KEY", "PW_PLATFORM_PROXY_HOST", "PW_PLATFORM_PROXY_TLS_NAME", "PW_INSECURE_TLS"} {
		t.Setenv(name, "")
	}
	t.Setenv("PATH", t.TempDir())
	p := newPlatform(new(string), new(string))
	p.keychain = nil
	p.transport = platformRoundTrip(func(*http.Request) (*http.Response, error) {
		t.Error("unexpected platform request")
		return nil, errors.New("no network in test")
	})
	return p
}

func savePlatformIdentity(t *testing.T, name string, id parallelworks.Identity) {
	t.Helper()
	err := parallelworks.UpdateCredentialConfig(t.Context(), func(cfg *parallelworks.CredentialConfig) error {
		id.Name = name
		cfg.Identities[name] = id
		cfg.CurrentIdentity = name
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func resolvedPlatformClient(t *testing.T, p *platform) *parallelworks.Client {
	t.Helper()
	client, err := p.Client(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestPlatformSelection(t *testing.T) {
	p := testPlatform(t)
	if _, err := p.Client(t.Context()); !errors.Is(err, parallelworks.ErrNoContextConfigured) || p.loginHost() != "" {
		t.Fatalf("missing credentials: %v", err)
	}
	savePlatformIdentity(t, "env", parallelworks.Identity{ApiKey: "env-key", Server: "env.test"})
	savePlatformIdentity(t, "flag", parallelworks.Identity{ApiKey: "flag-key", Server: "flag.test"})
	savePlatformIdentity(t, "file", parallelworks.Identity{ApiKey: "file-key", Server: "file.test"})
	check := func(pin, credential, server string) {
		t.Helper()
		if p.PinnedBy() != pin || !p.Resolves(credential) || p.Resolves("") || resolvedPlatformClient(t, p).PlatformHost() != server {
			t.Fatalf("wrong selection for %q", pin)
		}
	}
	check("", "file-key", "file.test")
	if name, server := p.Selected(); name != "" || server != "" || p.loginHost() != "file.test" {
		t.Error("file context should only supply the login host")
	}
	t.Setenv("PW_CONTEXT", "env")
	t.Setenv("PW_PLATFORM_HOST", "override.test")
	check("PW_CONTEXT", "env-key", "override.test")
	if len(p.SelectionArgs()) != 0 {
		t.Error("environment duplicated as flags")
	}
	*p.contextName, *p.platformHost = "flag", "https://flags.test:8443/"
	check("--context", "flag-key", "flags.test:8443")
	if !slices.Equal(p.SelectionArgs(), []string{"--context", "flag", "--platform-host", *p.platformHost}) || p.loginHost() != "flags.test:8443" {
		t.Error("flags did not carry through")
	}
	t.Setenv("PW_API_KEY", "pwoa_env")
	check("PW_API_KEY", "pwoa_env", "flags.test:8443")
	*p.platformHost = ""
	t.Setenv("PW_PLATFORM_HOST", "")
	check("PW_API_KEY", "pwoa_env", "flag.test")
	key := "pwt_" + base64.RawURLEncoding.EncodeToString([]byte("other.test")) + ".fake"
	t.Setenv("PW_API_KEY", key)
	check("PW_API_KEY", key, "other.test")
	if p.loginHost() != "flag.test" {
		t.Error("login used PW_API_KEY's platform")
	}
	if _, _, ok := p.RenewedSignIn(); ok {
		t.Error("static key is not renewable")
	}
}

func TestPlatformCredentialValidationAndStreams(t *testing.T) {
	p := testPlatform(t)
	t.Setenv("PW_API_KEY", "pwoa_other")
	key := "pwt_" + base64.RawURLEncoding.EncodeToString([]byte("platform.test")) + ".fake"
	login := true
	p.transport = platformRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "platform.test" {
			t.Error("wrong platform")
		}
		if user, password, ok := r.BasicAuth(); !ok || user != key || password != "" {
			t.Error("didn't use pasted credential")
		}
		if _, ok := r.Context().Deadline(); ok != login {
			t.Errorf("unexpected deadline, login=%v", login)
		}
		switch r.URL.Path {
		case "/api/auth/whoami":
			return platformResponse(200, `"user:ada"`), nil
		case "/api/auth/whoami/organization":
			return platformResponse(200, `"org"`), nil
		}
		return nil, errors.New("unexpected path")
	})
	if p.httpClient().Timeout != 30*time.Second {
		t.Fatal("login client timeout")
	}
	who, org, server, err := p.validateCredential(t.Context(), " "+key+" ")
	if err != nil || who != "user:ada" || org != "org" || server != "platform.test" {
		t.Fatalf("validation: %v", err)
	}
	login = false
	client, err := p.ClientFor(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetWhoami(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PW_API_KEY", key)
	if _, err := resolvedPlatformClient(t, p).GetWhoami(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ClientFor("pwoa_unnamed"); !errors.Is(err, parallelworks.ErrNoPlatformHost) {
		t.Fatal("used another credential's host")
	}
	for _, status := range []int{http.StatusFound, http.StatusUnauthorized} {
		calls := 0
		p.transport = platformRoundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			resp := platformResponse(status, `{"message":"`+key+`"}`)
			resp.Header.Set("Location", "https://elsewhere.test/"+key)
			return resp, nil
		})
		if _, _, _, err := p.validateCredential(t.Context(), key); err == nil || strings.Contains(err.Error(), key) || calls != 1 {
			t.Errorf("unsafe response handling: HTTP %d", status)
		}
	}
}

func TestPlatformRawRequestsStayOnOrigin(t *testing.T) {
	p := testPlatform(t)
	*p.platformHost = "platform.test"
	client, err := p.ClientFor("pwoa_fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetRaw(t.Context(), ".elsewhere.test/models"); !errors.Is(err, parallelworks.ErrOffPlatformRedirect) {
		t.Fatal("raw path changed the destination")
	}
	resp, err := client.Stream(t.Context(), http.MethodPost, "@elsewhere.test/models", strings.NewReader("{}"), nil)
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, parallelworks.ErrOffPlatformRedirect) {
		t.Fatal("stream path changed the destination")
	}
}

func TestPlatformRefreshAndReset(t *testing.T) {
	p := testPlatform(t)
	id := parallelworks.Identity{Server: "platform.test", ApiKey: "first"}
	savePlatformIdentity(t, "work", id)
	first := resolvedPlatformClient(t, p)
	fp, ok := p.IdentityFingerprint(first)
	if !ok || len(fp) != 64 || strings.Contains(fp, id.ApiKey) {
		t.Fatal("unexpected key fingerprint")
	}
	p.Refresh()
	if resolvedPlatformClient(t, p) != first {
		t.Fatal("unchanged client discarded")
	}
	p.Reset()
	second := resolvedPlatformClient(t, p)
	if next, _ := p.IdentityFingerprint(second); first == second || next != fp {
		t.Fatal("reset changed identity or reused client")
	}
	id.ApiKey = "second"
	savePlatformIdentity(t, "work", id)
	p.Refresh()
	third := resolvedPlatformClient(t, p)
	if next, _ := p.IdentityFingerprint(third); second == third || next == fp {
		t.Fatal("changed key ignored")
	}
	t.Setenv("PW_PLATFORM_PROXY_HOST", "proxy.test:8443")
	t.Setenv("PW_INSECURE_TLS", "1")
	p.Refresh()
	if dial, insecure := p.PlatformDialer(); dial == nil || !insecure || resolvedPlatformClient(t, p) == third {
		t.Fatal("stale proxy or TLS settings")
	}
	id.Server = "changed.test"
	savePlatformIdentity(t, "work", id)
	if resolvedPlatformClient(t, p).PlatformHost() != id.Server {
		t.Fatal("stale platform host")
	}
}

func TestPlatformPlainTokenRotationIsBoundToAccount(t *testing.T) {
	p := testPlatform(t)
	id := parallelworks.Identity{Server: "platform.test", Token: "first", CanonicalName: "user:ada@platform.test"}
	savePlatformIdentity(t, "work", id)
	client := resolvedPlatformClient(t, p)
	id.Token = "second"
	savePlatformIdentity(t, "work", id)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://platform.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Auth().Apply(req); err != nil || req.Header.Get("Authorization") != "Bearer second" {
		t.Fatal("didn't follow token rotation")
	}
	id.CanonicalName = "user:grace@platform.test"
	savePlatformIdentity(t, "work", id)
	req.Header.Del("Authorization")
	if err := client.Auth().Apply(req); err == nil || req.Header.Get("Authorization") != "" || client == resolvedPlatformClient(t, p) {
		t.Fatal("old token provider adopted a new account")
	}
}

func platformLoginID() parallelworks.Identity {
	return parallelworks.Identity{Server: "platform.test", Token: "pwoa_fixture", CanonicalName: "user:ada@platform.test", Organization: "org", OAuth: json.RawMessage(`{"clientId":"pw-cli","expiresAt":"2099-01-01T00:00:00Z","signInId":"login1"}`)}
}

func TestPlatformOAuthPinsHTTPSOrigin(t *testing.T) {
	p := testPlatform(t)
	id := platformLoginID()
	savePlatformIdentity(t, "work", id)
	first := resolvedPlatformClient(t, p)
	*p.platformHost = "https://PLATFORM.test:443/"
	if first != resolvedPlatformClient(t, p) {
		t.Fatal("equivalent HTTPS origin discarded")
	}
	for _, server := range []string{"http://platform.test", "other.test", "platform.test:444", "https://user@platform.test", "https://platform.test?", "platform.test#", "platform.test//", "platform.test/path", "platform.test:", "platform.test:65536", "platform.test:0", "[garbage]", "platform.test:443:443", "platform.test%2Fbad", "ſite.test", "https:///platform.test"} {
		*p.platformHost = server
		if c, err := p.Client(t.Context()); err == nil || c != nil {
			t.Errorf("accepted OAuth override %q", server)
		}
		_, token, ok := p.RenewedSignIn()
		if !ok || token == nil {
			t.Fatalf("allowed a static fallback at %q", server)
		}
		if value, err := token(t.Context()); err == nil || value != "" {
			t.Errorf("returned a token at %q", server)
		}
	}
	*p.platformHost = ""
	for _, server := range []string{"http://platform.test", "platform.test#", "platform.test/other", "https://platform.test:0"} {
		id.Server = server
		savePlatformIdentity(t, "work", id)
		if _, err := p.Client(t.Context()); err == nil || p.loginHost() != "" {
			t.Errorf("accepted saved origin %q", server)
		}
	}
	for _, target := range []string{"http://platform.test", "https://other.test", "https://platform.test:444"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := first.Auth().Apply(req); err == nil || req.Header.Get("Authorization") != "" {
			t.Errorf("provider allowed %q", target)
		}
	}
}

func TestPlatformOAuthRenewalAndReplacement(t *testing.T) {
	p := testPlatform(t)
	id := platformLoginID()
	savePlatformIdentity(t, "work", id)
	p.transport = platformRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "platform.test" {
			t.Fatal("unexpected platform")
		}
		switch r.URL.Path {
		case "/api/oidc/.well-known/openid-configuration":
			return platformResponse(200, `{"issuer":"https://platform.test/api/oidc","token_endpoint":"https://platform.test/api/oidc/token"}`), nil
		case "/api/oidc/token":
			if r.PostFormValue("refresh_token") != "fake-refresh" || r.Header.Get("Authorization") != "" {
				t.Error("wrong renewal credential")
			}
			return platformResponse(200, `{"token_type":"Bearer","expires_in":3600,"access_token":"pwoa_rotated","refresh_token":"fake-next"}`), nil
		case "/api/auth/whoami":
			if r.Header.Get("Authorization") != "Bearer pwoa_rotated" {
				t.Error("sent stale OAuth credential")
			}
			return platformResponse(200, `"user:ada"`), nil
		}
		return nil, errors.New("unexpected path")
	})
	first := resolvedPlatformClient(t, p)
	fp, ok := p.IdentityFingerprint(first)
	if !ok || len(fp) != 64 {
		t.Fatal("missing OAuth fingerprint")
	}
	name, token, ok := p.RenewedSignIn()
	if name != "login1" || !ok {
		t.Fatal("missing OAuth login")
	}
	id.OAuth = json.RawMessage(`{"clientId":"pw-cli","signInId":"login1","refreshToken":"fake-refresh","expiresAt":"2000-01-01T00:00:00Z"}`)
	savePlatformIdentity(t, "work", id)
	if _, err := first.GetWhoami(t.Context()); err != nil {
		t.Fatal(err)
	}
	if value, err := token(t.Context()); err != nil || value != "pwoa_rotated" {
		t.Fatal("renewed access token unavailable")
	}
	p.Refresh()
	if resolvedPlatformClient(t, p) != first {
		t.Fatal("rotation invalidated streaming client")
	}
	p.Reset()
	rebuilt := resolvedPlatformClient(t, p)
	if next, ok := p.IdentityFingerprint(rebuilt); !ok || next != fp {
		t.Fatal("rotation or reset changed identity")
	}
	id.OAuth = json.RawMessage(`{"clientId":"pw-cli","signInId":"login2","expiresAt":"2099-01-01T00:00:00Z"}`)
	savePlatformIdentity(t, "work", id)
	latest := resolvedPlatformClient(t, p)
	if next, ok := p.IdentityFingerprint(latest); !ok || next == fp || latest == rebuilt {
		t.Fatal("missed replacement login")
	}
	if _, ok := p.IdentityFingerprint(first); ok {
		t.Fatal("obsolete login is still named")
	}
	if value, err := token(t.Context()); !errors.Is(err, parallelworks.ErrSignInExpired) || value != "" {
		t.Fatal("old token callback adopted replacement login")
	}
	_, err := first.GetWhoami(t.Context())
	if cause := p.SignInFailure(fmt.Errorf("request: %w", err)); !errors.Is(cause, host.ErrSignInExpired) {
		t.Fatalf("sign-in failure: %v", cause)
	}
	if p.SignInFailure(errors.New("401 Unauthorized")) != nil {
		t.Error("unrelated HTTP failure classified as sign-in")
	}
}

func TestPlatformNeverFallsBackToCLIOrSavedAccessToken(t *testing.T) {
	p := testPlatform(t)
	for _, id := range []parallelworks.Identity{
		{Server: "platform.test", Token: "pwoa_stale", Workload: json.RawMessage(`{"clientId":"agent"}`)},
		{Server: "platform.test", Token: "pwoa_stale", OAuth: json.RawMessage(`{"clientId":"pw-cli"}`)},
	} {
		savePlatformIdentity(t, "work", id)
		if client, err := p.Client(t.Context()); client != nil || err == nil || strings.Contains(err.Error(), id.Token) {
			t.Fatal("unsafe unsupported credential handling")
		}
		_, token, ok := p.RenewedSignIn()
		if !ok || token == nil {
			t.Fatal("unsupported sign-in permits static tunnel fallback")
		}
		if value, err := token(t.Context()); err == nil || value != "" {
			t.Fatal("returned stale token")
		}
	}
	id := platformLoginID()
	id.OAuth = json.RawMessage(`{"clientId":"pw-cli","keychainAccount":"fixture-account","expiresAt":"2000-01-01T00:00:00Z"}`)
	savePlatformIdentity(t, "work", id)
	name, token, ok := p.RenewedSignIn()
	if !ok || name != "work" {
		t.Fatal("legacy login not named by context")
	}
	if value, err := token(t.Context()); !errors.Is(err, parallelworks.ErrOAuthKeychainUnavailable) || value != "" {
		t.Fatal("used expired token without keychain")
	}
	_, err := resolvedPlatformClient(t, p).GetWhoami(t.Context())
	if !errors.Is(p.SignInFailure(err), parallelworks.ErrOAuthKeychainUnavailable) {
		t.Fatal("missing keychain failure")
	}
}
