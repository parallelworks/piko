package hosttest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/host"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

var errNoPlatform = errors.New("the test set no platform")

// Platform is a platform at URL that this process signs in to with the credential a test resolves; a nil one has none.
type Platform struct {
	URL  string
	HTTP *http.Client
	// ContextName and PlatformHost are what Selected says this process was told to use, and Flags its SelectionArgs.
	ContextName, PlatformHost string
	Flags                     []string
	// Pin is what PinnedBy says picks this process's credential.
	Pin string
	// SignInWith stands in for the program's sign-in; nil fails it with ErrPasteSignIn.
	SignInWith func(ctx context.Context, prompt host.SignInPrompt) (string, error)
	// Renewed is the sign-in RenewedSignIn names.
	Renewed *SignIn
	// InsecureTLS is whether PlatformDialer skips verifying the platform's certificate, as a test platform's is not.
	InsecureTLS bool
	// Dial is the dial PlatformDialer gives, as a platform proxy's; nil dials directly.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)

	mu                    sync.Mutex
	credential, builtFrom string
	client                *parallelworks.Client
	saved                 []string
}

// NewPlatform is the platform srv serves, where this process resolves credential.
func NewPlatform(srv *httptest.Server, credential string) *Platform {
	return &Platform{URL: srv.URL, HTTP: srv.Client(), credential: credential}
}

// UsePlatform runs the rest of t on a development build whose platform is p. Tests that call it can't run in parallel.
func UsePlatform(t testing.TB, p *Platform) {
	t.Helper()
	h := DevelopmentBuild
	h.Platform = p
	Set(t, h)
}

// Resolve makes credential what this process resolves, as a sign-in saved in another shell does.
func (p *Platform) Resolve(credential string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.credential = credential
}

// Saved are the credentials Save saved, in order.
func (p *Platform) Saved() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.saved)
}

func (p *Platform) Client(context.Context) (*parallelworks.Client, error) {
	if p == nil {
		return nil, parallelworks.ErrNoCredentials
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.credential == "" {
		return nil, parallelworks.ErrNoCredentials
	}
	if p.client == nil {
		p.client, p.builtFrom = p.clientFor(p.credential), p.credential
	}
	return p.client, nil
}

func (p *Platform) Refresh() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.builtFrom != p.credential {
		p.client = nil
	}
}

func (p *Platform) Reset() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.client = nil
}

func (p *Platform) ClientFor(credential string) (*parallelworks.Client, error) {
	if p == nil {
		return nil, errNoPlatform
	}
	return p.clientFor(credential), nil
}

func (p *Platform) clientFor(credential string) *parallelworks.Client {
	var provider parallelworks.AuthProvider = &parallelworks.BasicAuth{Username: credential}
	if parallelworks.IsToken(credential) {
		provider = &parallelworks.BearerAuth{Token: credential}
	}
	opts := []parallelworks.ClientOption{parallelworks.WithAuth(provider)}
	if p.HTTP != nil {
		opts = append(opts, parallelworks.WithHTTPClient(p.HTTP))
	}
	return parallelworks.NewClient(p.URL, opts...)
}

// IdentityFingerprint names a sign-in by whom it names, and any other credential by itself.
func (*Platform) IdentityFingerprint(client *parallelworks.Client) (string, bool) {
	var who string
	switch provider := client.Auth().(type) {
	case nil:
		who = "none"
	case *parallelworks.BasicAuth:
		who = "basic\x00" + provider.Username + "\x00" + provider.Password
	case *parallelworks.BearerAuth:
		who = "bearer\x00" + provider.Token
	case *SignIn:
		who = "sign-in\x00" + provider.Who()
	default:
		return "", false
	}
	return client.PlatformHost() + "\x00" + who, true
}

func (*Platform) SignInFailure(error) error { return nil }

func (p *Platform) RenewedSignIn() (string, func(context.Context) (string, error), bool) {
	if p == nil || p.Renewed == nil {
		return "", nil, false
	}
	return p.Renewed.Who(), p.Renewed.Token, true
}

func (p *Platform) PlatformDialer() (func(ctx context.Context, network, addr string) (net.Conn, error), bool) {
	if p == nil {
		return nil, false
	}
	return p.Dial, p.InsecureTLS
}

func (p *Platform) Selected() (string, string) {
	if p == nil {
		return "", ""
	}
	return p.ContextName, p.PlatformHost
}

func (p *Platform) SelectionArgs() []string {
	if p == nil {
		return nil
	}
	return p.Flags
}

func (p *Platform) PinnedBy() string {
	if p == nil {
		return ""
	}
	return p.Pin
}

func (p *Platform) Resolves(credential string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.credential == credential
}

// Save asks the platform whom credential signs in as, and resolves it from then on unless Pin picks another.
func (p *Platform) Save(ctx context.Context, credential string, _ io.Writer) (string, error) {
	if p == nil {
		return "", errNoPlatform
	}
	whoami, err := p.clientFor(credential).GetWhoami(ctx)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.saved = append(p.saved, credential)
	if p.Pin == "" {
		p.credential = credential
	}
	p.client = nil
	return strings.TrimPrefix(*whoami, "user:"), nil
}

func (p *Platform) SignIn(ctx context.Context, prompt host.SignInPrompt) (string, error) {
	if p == nil || p.SignInWith == nil {
		return "", fmt.Errorf("%w: the test set no sign-in", host.ErrPasteSignIn)
	}
	subject, err := p.SignInWith(ctx, prompt)
	if err == nil {
		p.Reset()
	}
	return subject, err
}

func (*Platform) PromptCredential() (string, error) {
	return "", errors.New("a test has no terminal to prompt on")
}

// SignIn is a saved sign-in that names who and sends token, read as each request goes out.
type SignIn struct {
	mu         sync.Mutex
	who, token string
}

func NewSignIn(who, token string) *SignIn { return &SignIn{who: who, token: token} }

// Set renews the sign-in with token, or replaces it with another login where who changes.
func (s *SignIn) Set(who, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.who, s.token = who, token
}

func (s *SignIn) Who() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.who
}

func (s *SignIn) Token(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token, nil
}

func (s *SignIn) Apply(req *http.Request) error {
	token, err := s.Token(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	return err
}
