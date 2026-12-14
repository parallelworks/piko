package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/internal/env"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/parallelworks/sdk/go/v8/platformhttp"
)

var (
	_ host.Platform  = (*platform)(nil)
	_ host.Selection = (*platform)(nil)
)

type platform struct {
	contextName, platformHost *string
	keychain                  parallelworks.OAuthKeychain
	transport                 http.RoundTripper

	mu     sync.Mutex
	source platformSource
	cached *parallelworks.Client
	http   *http.Client
}

func newPlatform(contextName, platformHost *string) *platform {
	if contextName == nil {
		contextName = new(string)
	}
	if platformHost == nil {
		platformHost = new(string)
	}
	return &platform{contextName: contextName, platformHost: platformHost, keychain: standaloneKeychain()}
}

func (p *platform) Selected() (string, string) {
	return cmp.Or(*p.contextName, env.PlatformContext()), cmp.Or(*p.platformHost, env.PlatformHost())
}

func (p *platform) SelectionArgs() []string {
	var args []string
	if *p.contextName != "" {
		args = append(args, "--context", *p.contextName)
	}
	if *p.platformHost != "" {
		args = append(args, "--platform-host", *p.platformHost)
	}
	return args
}

func (p *platform) PinnedBy() string {
	switch {
	case env.HasAPIKey():
		return "PW_API_KEY"
	case *p.contextName != "":
		return "--context"
	case env.PlatformContext() != "":
		return "PW_CONTEXT"
	}
	return ""
}

func (p *platform) Resolves(credential string) bool {
	id, _, err := p.resolve()
	return err == nil && credential != "" && id.Credential() == credential
}

func platformHTTPConfig() platformhttp.Config {
	return platformhttp.Config{InsecureTLS: env.InsecureTLS()}
}

func (*platform) PlatformDialer() (func(context.Context, string, string) (net.Conn, error), bool) {
	cfg := platformHTTPConfig()
	return cfg.DialContext(), cfg.InsecureTLS
}

func (p *platform) httpClient() *http.Client {
	if p.transport == nil {
		return parallelworks.NewPlatformHTTPClient(platformHTTPConfig())
	}
	return parallelworks.SafeRedirects(&http.Client{Transport: p.transport, CheckRedirect: parallelworks.CheckPlatformRedirect, Timeout: 30 * time.Second})
}

var platformLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func platformOrigin(server string) (*url.URL, error) {
	badHost := errors.New("expected a platform host with an optional port")
	if !strings.Contains(server, "://") {
		server = "https://" + server
	}
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(server, "?#%") || strings.HasSuffix(u.Host, ":") || u.Path != "" && u.Path != "/" {
		return nil, badHost
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, badHost
		}
	}
	if strings.HasPrefix(u.Host, "[") {
		if ip, err := netip.ParseAddr(u.Hostname()); err != nil || !ip.Is6() {
			return nil, badHost
		}
	} else {
		name := strings.TrimSuffix(u.Hostname(), ".")
		if len(name) > 253 {
			return nil, badHost
		}
		for label := range strings.SplitSeq(name, ".") {
			if !platformLabel.MatchString(label) {
				return nil, badHost
			}
		}
	}
	u.Path = ""
	return u, nil
}

func (p *platform) loginHost() string {
	name, server := p.Selected()
	if server == "" {
		cfg, err := parallelworks.LoadCredentialConfig()
		if err != nil {
			return ""
		}
		server = cfg.Identities[cmp.Or(name, cfg.CurrentIdentity)].Server
	}
	u, err := platformOrigin(server)
	if err != nil || u.Scheme != "https" {
		return ""
	}
	return u.Host
}

type platformTransport struct {
	http.RoundTripper
	origin string
}

func (t platformTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// The SDK appends raw paths to the host. Check the initial URL too, before redirect policy takes over.
	if req.Response == nil && (req.URL.User != nil || req.URL.Scheme+"://"+req.URL.Host != t.origin) {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, &parallelworks.RedirectRefusedError{Err: parallelworks.ErrOffPlatformRedirect}
	}
	return t.RoundTripper.RoundTrip(req)
}

func (t platformTransport) CloseIdleConnections() {
	if c, ok := t.RoundTripper.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

func platformClient(origin string, auth parallelworks.AuthProvider, client *http.Client) *parallelworks.Client {
	client.Transport = platformTransport{client.Transport, origin}
	retry := parallelworks.DefaultRetryConfig()
	retry.BaseDelay, retry.MaxDelay = 200*time.Millisecond, 5*time.Second
	return parallelworks.NewClient(origin, parallelworks.WithAuth(auth), parallelworks.WithHTTPClient(client),
		parallelworks.WithRetry(retry), parallelworks.WithProblemDetails(parallelworks.AcceptLanguageFromEnv()))
}

func platformStaticAuth(credential string) parallelworks.AuthProvider {
	if parallelworks.IsToken(credential) {
		return &parallelworks.BearerAuth{Token: credential}
	}
	return &parallelworks.BasicAuth{Username: credential}
}

func (p *platform) credentialOrigin(credential string) (*url.URL, error) {
	if credential == "" || strings.IndexFunc(credential, unicode.IsControl) >= 0 {
		return nil, parallelworks.ErrInvalidCredential
	}
	_, server := p.Selected()
	if server == "" {
		var err error
		server, err = parallelworks.ExtractPlatformHost(credential)
		if err != nil {
			return nil, err
		}
	}
	return platformOrigin(server)
}

func (p *platform) ClientFor(credential string) (*parallelworks.Client, error) {
	credential = strings.TrimSpace(credential)
	origin, err := p.credentialOrigin(credential)
	if err != nil {
		return nil, err
	}
	client := p.httpClient()
	client.Timeout = 0
	return platformClient(origin.String(), platformStaticAuth(credential), client), nil
}

func (p *platform) validateCredential(ctx context.Context, credential string) (who, org, server string, err error) {
	credential = strings.TrimSpace(credential)
	origin, err := p.credentialOrigin(credential)
	if err != nil {
		return "", "", "", err
	}
	if origin.Scheme != "https" {
		return "", "", "", errors.New("saving a credential requires an HTTPS platform host")
	}
	hc := p.httpClient()
	defer hc.CloseIdleConnections()
	who, org, err = parallelworks.VerifyCredential(ctx, origin.Host, credential, hc)
	if err != nil {
		return "", "", "", err
	}
	return who, org, origin.Host, nil
}

type platformAccount struct {
	path, name, server, canonical, organization string
	SignInID                                    string `json:"signInId"`
	KeychainAccount                             string `json:"keychainAccount"`
}

func accountFor(path, name string, id *parallelworks.Identity) (platformAccount, error) {
	a := platformAccount{path: path, name: name, server: id.Server, canonical: id.CanonicalName, organization: id.Organization}
	if len(id.Workload) != 0 {
		return a, errors.New("piko cannot use an enrolled workload; select a personal sign-in or API key")
	}
	if len(id.OAuth) != 0 && (json.Unmarshal(id.OAuth, &a) != nil || a.SignInID == "" && a.KeychainAccount == "" || id.ApiKey != "") {
		return a, parallelworks.ErrSignInExpired
	}
	return a, nil
}

type platformSource struct {
	account           platformAccount
	origin, transport string
	static            [sha256.Size]byte
}

func (p *platform) resolve() (*parallelworks.Identity, platformSource, error) {
	var src platformSource
	path, err := parallelworks.DefaultCredentialConfigPath()
	if err != nil {
		return nil, src, err
	}
	cfg, err := parallelworks.LoadCredentialConfigFrom(path)
	if err != nil {
		return nil, src, err
	}
	name, override := p.Selected()
	name = cmp.Or(name, cfg.CurrentIdentity)
	// An override may choose a static credential's server, but must never replace the server an OAuth login pins.
	var id *parallelworks.Identity
	if env.HasAPIKey() {
		id, err = cfg.ResolveIdentity(parallelworks.WithContext(name), parallelworks.WithPlatformHost(override))
		name = ""
	} else {
		id, err = cfg.ResolveIdentity(parallelworks.WithContext(name))
	}
	if err != nil {
		return nil, src, err
	}
	src.account, err = accountFor(path, name, id)
	if err != nil {
		return id, src, err
	}
	origin, err := platformOrigin(cmp.Or(override, id.Server))
	if err != nil {
		return id, src, err
	}
	if len(id.OAuth) != 0 {
		saved, err := platformOrigin(id.Server)
		if err != nil || saved.Scheme != "https" || origin.Scheme != "https" || !strings.EqualFold(saved.Hostname(), origin.Hostname()) ||
			cmp.Or(saved.Port(), "443") != cmp.Or(origin.Port(), "443") {
			return id, src, errors.New("a saved sign-in requires its own HTTPS platform origin")
		}
		origin = saved
	} else if id.Credential() == "" {
		return id, src, parallelworks.ErrNoCredentials
	} else if name == "" || id.ApiKey != "" {
		src.static = sha256.Sum256([]byte(id.Credential()))
	}
	src.origin, src.transport = origin.String(), platformHTTPConfig().Key()
	return id, src, nil
}

func (p *platform) Client(ctx context.Context) (*parallelworks.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return p.selectedClient()
}

func (p *platform) selectedClient() (*parallelworks.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id, src, err := p.resolve()
	if err != nil {
		p.cached = nil
		return nil, err
	}
	if p.cached != nil && p.source == src {
		return p.cached, nil
	}
	p.cached = nil
	hc := p.httpClient()
	var provider parallelworks.AuthProvider
	switch {
	case len(id.OAuth) != 0:
		auth, err := parallelworks.NewOAuthAuth(parallelworks.OAuthOptions{Context: src.account.name, HTTPClient: hc, Keychain: p.keychain})
		if err != nil {
			return nil, err
		}
		// The SDK opened the file again. Don't pair a replacement login with the first read's identity.
		if !auth.MatchesIdentity(*id) || "https://"+auth.PlatformHost() != src.origin {
			return nil, parallelworks.ErrSignInExpired
		}
		provider = &platformTokenAuth{account: src.account, oauth: auth}
	case src.account.name != "" && id.ApiKey == "":
		// A cluster agent can rotate a plain token while a stream client lives.
		provider = &platformTokenAuth{account: src.account}
	default:
		provider = platformStaticAuth(id.Credential())
	}
	hc.Timeout = 0
	p.http, p.source = hc, src
	p.cached = platformClient(src.origin, provider, hc)
	return p.cached, nil
}

func (p *platform) Refresh() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cached != nil {
		if _, src, err := p.resolve(); err != nil || src != p.source {
			p.cached, p.http = nil, nil
		}
	}
}

func (p *platform) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.http != nil {
		p.http.CloseIdleConnections()
	}
	p.cached, p.http = nil, nil
}

type platformTokenAuth struct {
	account platformAccount
	oauth   *parallelworks.OAuthAuth
}

func (a platformAccount) current() (*parallelworks.Identity, error) {
	cfg, err := parallelworks.LoadCredentialConfigFrom(a.path)
	if err != nil {
		return nil, err
	}
	id, ok := cfg.Identities[a.name]
	current, err := accountFor(a.path, a.name, &id)
	if !ok || err != nil || current != a || id.ApiKey != "" || len(id.OAuth) == 0 && id.Token == "" {
		return nil, parallelworks.ErrSignInExpired
	}
	return &id, nil
}

type platformSignInError struct{ error }

func (e *platformSignInError) Unwrap() error { return e.error }

func (a *platformTokenAuth) Apply(req *http.Request) error {
	var err error
	if a.oauth != nil {
		err = a.oauth.Apply(req)
	} else {
		var id *parallelworks.Identity
		id, err = a.account.current()
		if err == nil {
			err = (&parallelworks.BearerAuth{Token: id.Token}).Apply(req)
		}
	}
	if err != nil {
		return &platformSignInError{err}
	}
	return nil
}

func (*platform) SignInFailure(err error) error {
	failure, ok := errors.AsType[*platformSignInError](err)
	if !ok {
		return nil
	}
	if errors.Is(failure, parallelworks.ErrSignInExpired) {
		return host.ErrSignInExpired
	}
	return failure.error
}

func (p *platform) RenewedSignIn() (string, func(context.Context) (string, error), bool) {
	client, err := p.selectedClient()
	if err != nil {
		// A false result lets the tunnel fall back to the token on disk, even for a rejected sign-in.
		if id, _, _ := p.resolve(); id != nil && (len(id.Workload) != 0 || len(id.OAuth) != 0) {
			return "unavailable", func(context.Context) (string, error) { return "", err }, true
		}
		return "", nil, false
	}
	auth, ok := client.Auth().(*platformTokenAuth)
	if !ok || auth.oauth == nil {
		return "", nil, false
	}
	return cmp.Or(auth.account.SignInID, auth.account.name), auth.oauth.Token, true
}

func (*platform) IdentityFingerprint(client *parallelworks.Client) (string, bool) {
	if client == nil {
		return "", false
	}
	var who []string
	switch provider := client.Auth().(type) {
	case nil:
		who = []string{"none"}
	case *parallelworks.BasicAuth:
		who = []string{"basic", provider.Username, provider.Password}
	case *parallelworks.BearerAuth:
		who = []string{"bearer", provider.Token}
	case *platformTokenAuth:
		a := provider.account
		if _, err := a.current(); err != nil {
			return "", false
		}
		who = []string{"sign-in", a.name, cmp.Or(a.SignInID, a.KeychainAccount), a.canonical, a.organization}
	default:
		return "", false
	}
	sum := sha256.Sum256([]byte(strings.Join(append([]string{client.PlatformHost()}, who...), "\x00")))
	return hex.EncodeToString(sum[:]), true
}
