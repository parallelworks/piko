package code

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/internal/auth"
	"github.com/parallelworks/core/internal/auth/authtest"
	"github.com/parallelworks/core/internal/client"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

// daemonPlatform is a platform the daemon reaches over its own transport, counting the TLS handshakes made to it.
type daemonPlatform struct {
	host       string
	handshakes atomic.Int32
	mu         sync.Mutex
	sent       string
}

func newDaemonPlatform(t *testing.T) *daemonPlatform {
	t.Helper()
	setTestHome(t)
	signInTestEnv(t)
	p := &daemonPlatform{}
	srv := authtest.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.sent = r.Header.Get("Authorization")
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode("user:ada")
	}))
	p.host = strings.TrimPrefix(srv.URL, "https://")
	// HTTPClientOverride would stand in for the transport the daemon builds, so a rebuilt one would not show.
	prevHTTP, prevInsecure := auth.HTTPClientOverride, client.InsecureTLS
	auth.HTTPClientOverride, client.InsecureTLS = nil, true
	t.Cleanup(func() { auth.HTTPClientOverride, client.InsecureTLS = prevHTTP, prevInsecure })
	auth.ResetSDKClient()
	t.Cleanup(auth.ResetSDKClient)
	return p
}

// save writes a context and selects it as `pw auth` in another shell does, unseen by this process's client cache.
func (p *daemonPlatform) save(t *testing.T, name string, identity auth.Identity) {
	t.Helper()
	identity.Server, identity.Name = p.host, name
	if err := auth.UpdateCredentials(t.Context(), func(creds *auth.CredentialFileFormat) error {
		if creds.Identities == nil {
			creds.Identities = map[string]auth.Identity{}
		}
		creds.Identities[name] = identity
		creds.CurrentIdentity = name
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// credentialSentBy sends a request with sdk and returns the Authorization it carried.
func (p *daemonPlatform) credentialSentBy(t *testing.T, sdk *parallelworks.Client) string {
	t.Helper()
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{TLSHandshakeStart: func() { p.handshakes.Add(1) }})
	if _, err := sdk.GetWhoami(ctx); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sent
}

func basicAuth(apiKey string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(apiKey+":"))
}

func signInIdentity(token string) auth.Identity {
	return auth.Identity{Token: token, OAuth: &auth.OAuthSession{ClientId: auth.OAuthClientId, SignInId: "grace-login", ExpiresAt: time.Now().Add(time.Hour)}}
}

// Each session build, model list and tunnel serve gets the client and connections the daemon already has while its
// credential holds, which a renewed access token, read on each request, does not change.
func TestDaemonPlatformClientKeepsItsConnectionsWhileTheCredentialHolds(t *testing.T) {
	platform := newDaemonPlatform(t)
	platform.save(t, "ada", auth.Identity{ApiKey: "pwt_ada"})
	s := &appServer{newClient: daemonPlatformClient(t.Context())}

	first := s.sdkClient()
	platform.credentialSentBy(t, first)
	second := s.sdkClient()
	platform.credentialSentBy(t, second)
	if second != first {
		t.Error("the daemon built a new platform client although the credential it resolves is unchanged")
	}
	if n := platform.handshakes.Load(); n != 1 {
		t.Errorf("the daemon made %d TLS handshakes to the platform, want 1", n)
	}

	platform.save(t, "grace", signInIdentity("pwoa_grace"))
	signedIn := s.sdkClient()
	platform.credentialSentBy(t, signedIn)
	platform.save(t, "grace", signInIdentity("pwoa_grace_renewed"))
	if renewed := s.sdkClient(); renewed != signedIn {
		t.Error("the daemon built a new platform client for a renewed access token")
	}
	if got := platform.credentialSentBy(t, signedIn); got != "Bearer pwoa_grace_renewed" {
		t.Errorf("the sign-in's client sent %q, want the renewed token", got)
	}
}

// A credential another shell saves or selects after the daemon started reaches the next client the daemon resolves.
func TestDaemonPlatformClientTakesACredentialChangedElsewhere(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, p *daemonPlatform) string{
		"API key replaced": func(t *testing.T, p *daemonPlatform) string {
			p.save(t, "ada", auth.Identity{ApiKey: "pwt_ada_rotated"})
			return basicAuth("pwt_ada_rotated")
		},
		"another context selected": func(t *testing.T, p *daemonPlatform) string {
			p.save(t, "grace", signInIdentity("pwoa_grace"))
			return "Bearer pwoa_grace"
		},
	} {
		t.Run(name, func(t *testing.T) {
			platform := newDaemonPlatform(t)
			platform.save(t, "ada", auth.Identity{ApiKey: "pwt_ada"})
			s := &appServer{newClient: daemonPlatformClient(t.Context())}
			if got := platform.credentialSentBy(t, s.sdkClient()); got != basicAuth("pwt_ada") {
				t.Fatalf("the daemon sent %q before the change, want ada's API key", got)
			}

			want := change(t, platform)
			if got := platform.credentialSentBy(t, s.sdkClient()); got != want {
				t.Errorf("the daemon sent %q after the change, want %q", got, want)
			}
		})
	}
}
