package code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/core/internal/auth/authtest"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/internal/auth"
	"github.com/parallelworks/core/internal/client"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/rs/zerolog"
	"github.com/zalando/go-keyring"
)

// signInPlatform is a platform that records the bearer token each API request sends.
type signInPlatform struct {
	host string
	mu   sync.Mutex
	seen []string
}

func newSignInPlatform(t *testing.T) *signInPlatform {
	t.Helper()
	p := &signInPlatform{}
	srv := authtest.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r.Header.Get("Authorization"))
		p.mu.Unlock()
		http.NotFound(w, r)
	}))
	prevHTTP := auth.HTTPClientOverride
	auth.HTTPClientOverride = srv.Client()
	t.Cleanup(func() { auth.HTTPClientOverride = prevHTTP })
	prevInsecure := client.InsecureTLS
	client.InsecureTLS = true
	t.Cleanup(func() { client.InsecureTLS = prevInsecure })
	p.host = strings.TrimPrefix(srv.URL, "https://")
	return p
}

// saveSignIn saves a login as the named context and makes it current, as `pw auth login` does.
func (p *signInPlatform) saveSignIn(t *testing.T, name, token string) {
	t.Helper()
	if err := auth.UpdateCredentials(t.Context(), func(creds *auth.CredentialFileFormat) error {
		if creds.Identities == nil {
			creds.Identities = map[string]auth.Identity{}
		}
		creds.Identities[name] = auth.Identity{
			Server: p.host, Name: name, CanonicalName: "user:" + name + "@" + p.host, Organization: "acme", Token: token,
			OAuth: &auth.OAuthSession{ClientId: auth.OAuthClientId, SignInId: name + "-login", ExpiresAt: time.Now().Add(time.Hour), RefreshToken: "pwor_" + name},
		}
		creds.CurrentIdentity = name
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	auth.ResetSDKClient()
}

// tokenSentBy reports the bearer token a request from sdk carries.
func (p *signInPlatform) tokenSentBy(t *testing.T, sdk *parallelworks.Client) string {
	t.Helper()
	_, _ = sdk.GetWhoami(t.Context())
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.seen) == 0 {
		t.Fatal("the client sent no request to the platform")
	}
	return p.seen[len(p.seen)-1]
}

// signInRecorder stands in for the TUI's sign-in panel.
type signInRecorder struct {
	strings.Builder
	browser []auth.BrowserPrompt
	device  []auth.DeviceCodePrompt
}

func (r *signInRecorder) BrowserURL(p auth.BrowserPrompt)    { r.browser = append(r.browser, p) }
func (r *signInRecorder) DeviceCode(p auth.DeviceCodePrompt) { r.device = append(r.device, p) }

func withPlatformLogin(t *testing.T, fake func(context.Context, auth.LoginOptions) (string, error)) {
	t.Helper()
	prev := platformLogin
	platformLogin = fake
	t.Cleanup(func() { platformLogin = prev })
}

func signInTestEnv(t *testing.T) {
	t.Helper()
	keyring.MockInit()
	t.Setenv("PW_API_KEY", "")
	t.Setenv("PW_CONTEXT", "")
	t.Setenv("PW_PLATFORM_HOST", "")
}

// /auth signs in to the current context's platform, and the TUI's runner and the daemon's session
// both send the new sign-in's token afterwards, without a restart.
func TestClientRunnerSignInSwitchesTheSessionToTheNewLogin(t *testing.T) {
	rig := newClientTestRig(t)
	signInTestEnv(t)
	platform := newSignInPlatform(t)
	platform.saveSignIn(t, "ada", "pwoa_ada")
	id := rig.newSession(t)
	runner := rig.runner(t, id)

	var gotHost string
	withPlatformLogin(t, func(_ context.Context, opts auth.LoginOptions) (string, error) {
		gotHost = opts.Host
		if opts.OpenBrowser == nil {
			t.Error("the sign-in cannot open a browser")
		}
		fmt.Fprintf(opts.Out, "Could not open a browser, so signing in with a code instead.\n")
		if opts.OnBrowserURL == nil || opts.OnDeviceCode == nil {
			t.Fatal("the sign-in has nowhere to show its link or code")
		}
		opts.OnDeviceCode(auth.DeviceCodePrompt{Host: opts.Host, VerificationUri: "https://" + opts.Host + "/device", UserCode: "BCDF-GHJK"})
		platform.saveSignIn(t, "grace", "pwoa_grace")
		return "grace", nil
	})

	var out signInRecorder
	msg, err := runner.SignIn(t.Context(), &out)
	if err != nil {
		t.Fatal(err)
	}
	if gotHost != platform.host {
		t.Errorf("signed in to %q, want the current context's %q", gotHost, platform.host)
	}
	if !strings.Contains(out.String(), "Could not open a browser") {
		t.Errorf("the sign-in's other lines did not reach the TUI: %q", out.String())
	}
	if len(out.device) != 1 || out.device[0].UserCode != "BCDF-GHJK" {
		t.Errorf("the device code did not reach the TUI: %+v", out.device)
	}
	if msg != "Re-authenticated as grace. You can continue chatting." {
		t.Errorf("message = %q", msg)
	}
	if got := platform.tokenSentBy(t, runner.CurrentClient()); got != "Bearer pwoa_grace" {
		t.Errorf("the TUI's client sends %q after signing in, want the new sign-in's token", got)
	}
	if got := platform.tokenSentBy(t, rig.server.get(id).agent.CurrentClient()); got != "Bearer pwoa_grace" {
		t.Errorf("the daemon's session sends %q after signing in, want the new sign-in's token", got)
	}
}

func TestClientRunnerSignInFallsBackToPaste(t *testing.T) {
	rig := newClientTestRig(t)
	signInTestEnv(t)
	platform := newSignInPlatform(t)
	platform.saveSignIn(t, "ada", "pwoa_ada")
	id := rig.newSession(t)

	t.Run("platform that turned the pw CLI off", func(t *testing.T) {
		withPlatformLogin(t, func(context.Context, auth.LoginOptions) (string, error) {
			return "", auth.ErrSignInDisabled
		})
		_, err := rig.runner(t, id).SignIn(t.Context(), &signInRecorder{})
		if !errors.Is(err, tui.ErrPasteSignIn) || !strings.Contains(err.Error(), "administrator turned off") {
			t.Fatalf("err = %v, want ErrPasteSignIn saying an administrator turned the CLI off", err)
		}
	})

	t.Run("host that is not a platform", func(t *testing.T) {
		withPlatformLogin(t, func(context.Context, auth.LoginOptions) (string, error) {
			return "", &auth.NotAPlatformError{Host: "example.com"}
		})
		_, err := rig.runner(t, id).SignIn(t.Context(), &signInRecorder{})
		if !errors.Is(err, tui.ErrPasteSignIn) || !strings.Contains(err.Error(), "example.com is not an ACTIVATE platform") {
			t.Fatalf("err = %v, want ErrPasteSignIn saying example.com is not a platform", err)
		}
	})

	for name, loginErr := range map[string]error{
		"proxy blocking sign-in": &auth.SignInBlockedError{Host: "example.com", StatusCode: http.StatusForbidden},
		"unusable sign-in":       auth.ErrUnusableSignIn,
	} {
		t.Run(name, func(t *testing.T) {
			withPlatformLogin(t, func(context.Context, auth.LoginOptions) (string, error) {
				return "", loginErr
			})
			_, err := rig.runner(t, id).SignIn(t.Context(), &signInRecorder{})
			if !errors.Is(err, tui.ErrPasteSignIn) {
				t.Fatalf("err = %v, want ErrPasteSignIn", err)
			}
		})
	}

	t.Run("attached to a remote resource", func(t *testing.T) {
		withPlatformLogin(t, func(context.Context, auth.LoginOptions) (string, error) {
			t.Error("signed in on this machine for a session whose resource keeps its own sign-in")
			return "", nil
		})
		runner, _, err := NewClientRunner(t.Context(), rig.dial, rig.sdk, id, rig.ws, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(runner.Close)
		if _, err := runner.SignIn(t.Context(), &signInRecorder{}); !errors.Is(err, tui.ErrPasteSignIn) {
			t.Fatalf("err = %v, want ErrPasteSignIn", err)
		}
	})

	t.Run("no platform host", func(t *testing.T) {
		if err := auth.CreateOrUpdateCredentialsFile(&auth.CredentialFileFormat{}); err != nil {
			t.Fatal(err)
		}
		withPlatformLogin(t, func(context.Context, auth.LoginOptions) (string, error) {
			t.Error("signed in with no platform host")
			return "", nil
		})
		if _, err := rig.runner(t, id).SignIn(t.Context(), &signInRecorder{}); !errors.Is(err, tui.ErrPasteSignIn) {
			t.Fatalf("err = %v, want ErrPasteSignIn", err)
		}
	})
}

// /auth before the first prompt has no daemon session to tell; the session created later reads the store itself.
func TestClientRunnerSignInBeforeTheSessionExists(t *testing.T) {
	rig := newClientTestRig(t)
	signInTestEnv(t)
	platform := newSignInPlatform(t)
	platform.saveSignIn(t, "ada", "pwoa_ada")
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
	t.Cleanup(runner.Close)
	withPlatformLogin(t, func(context.Context, auth.LoginOptions) (string, error) {
		platform.saveSignIn(t, "grace", "pwoa_grace")
		return "grace", nil
	})

	if _, err := runner.SignIn(t.Context(), &signInRecorder{}); err != nil {
		t.Fatal(err)
	}
	if got := platform.tokenSentBy(t, runner.CurrentClient()); got != "Bearer pwoa_grace" {
		t.Errorf("the TUI's client sends %q after signing in, want the new sign-in's token", got)
	}
}

// A client that reaches /auth through the daemon, such as remote control, gets told where to sign in instead of a prompt nobody can answer.
func TestDaemonAuthCommandPointsAtTheTerminal(t *testing.T) {
	rig := newClientTestRig(t)
	id := rig.newSession(t)

	_, err := rig.runner(t, id).HandleSlashCommand(t.Context(), "auth", "")
	if err == nil || !strings.Contains(err.Error(), "run /auth there, or pw auth on that machine") {
		t.Fatalf("err = %v, want it to point at the terminal running piko", err)
	}
}

// A sign-in the session would never use is refused before it is saved, for the browser and the paste alike.
func TestClientRunnerSignInRefusesWhenTheEnvironmentPicksTheCredential(t *testing.T) {
	rig := newClientTestRig(t)
	signInTestEnv(t)
	platform := newSignInPlatform(t)
	platform.saveSignIn(t, "ada", "pwoa_ada")
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	withPlatformLogin(t, func(context.Context, auth.LoginOptions) (string, error) {
		t.Error("signed in although the environment picks the session's credential")
		return "", nil
	})

	for _, override := range []string{"PW_API_KEY", "PW_CONTEXT"} {
		t.Run(override, func(t *testing.T) {
			t.Setenv(override, "ada")
			if _, err := runner.SignIn(t.Context(), &signInRecorder{}); err == nil || !strings.Contains(err.Error(), override+" sets the credential") {
				t.Errorf("SignIn err = %v, want it to name %s", err, override)
			}
			if _, err := runner.ReauthenticateWithCredential(t.Context(), "pwt_grace"); err == nil || !strings.Contains(err.Error(), override+" sets the credential") {
				t.Errorf("ReauthenticateWithCredential err = %v, want it to name %s", err, override)
			}
		})
	}
	creds, err := auth.GetCredentialsFromFilesystem()
	if err != nil {
		t.Fatal(err)
	}
	if creds.CurrentIdentity != "ada" || len(creds.Identities) != 1 {
		t.Errorf("credentials changed to current %q with %d contexts, want ada's alone", creds.CurrentIdentity, len(creds.Identities))
	}
}

// `pw piko attach` before the first prompt has no session on the resource to hand a credential to.
func TestClientRunnerAttachSignInBeforeTheSessionExists(t *testing.T) {
	rig := newClientTestRig(t)
	signInTestEnv(t)
	platform := newSignInPlatform(t)
	platform.saveSignIn(t, "ada", "pwoa_ada")
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, true)
	t.Cleanup(runner.Close)

	if _, err := runner.SignIn(t.Context(), &signInRecorder{}); !errors.Is(err, errSignInOnResource) {
		t.Errorf("SignIn err = %v, want it to send the person to the resource", err)
	}
	if _, err := runner.ReauthenticateWithCredential(t.Context(), "pwt_grace"); !errors.Is(err, errSignInOnResource) {
		t.Errorf("ReauthenticateWithCredential err = %v, want it to send the person to the resource", err)
	}
	creds, err := auth.GetCredentialsFromFilesystem()
	if err != nil {
		t.Fatal(err)
	}
	if creds.CurrentIdentity != "ada" || len(creds.Identities) != 1 {
		t.Errorf("credentials changed to current %q with %d contexts, want ada's alone", creds.CurrentIdentity, len(creds.Identities))
	}
}

// The sign-in's warnings reach the transcript; the global logger would write over the full-screen TUI.
func TestClientRunnerSignInLogsToTheTranscript(t *testing.T) {
	rig := newClientTestRig(t)
	signInTestEnv(t)
	platform := newSignInPlatform(t)
	platform.saveSignIn(t, "ada", "pwoa_ada")
	runner := rig.runner(t, rig.newSession(t))
	withPlatformLogin(t, func(ctx context.Context, _ auth.LoginOptions) (string, error) {
		zerolog.Ctx(ctx).Warn().Msg("Could not sign the replaced login out on the platform")
		zerolog.Ctx(ctx).Debug().Msg("noise")
		platform.saveSignIn(t, "grace", "pwoa_grace")
		return "grace", nil
	})

	var out signInRecorder
	if _, err := runner.SignIn(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Could not sign the replaced login out") || strings.Contains(out.String(), "noise") {
		t.Errorf("transcript got %q, want the warning alone", out.String())
	}
}

// grantingPlatform answers whoami for token alone and refuses every other credential.
func grantingPlatform(t *testing.T, token string) {
	t.Helper()
	srv := authtest.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/auth/whoami":
			_ = json.NewEncoder(w).Encode("user:grace")
		case "/api/auth/whoami/organization":
			_ = json.NewEncoder(w).Encode("acme")
		default:
			http.NotFound(w, r)
		}
	}))
	usePlatform(t, srv)
}

// usePlatform sends this process's sign-ins and platform requests to srv.
func usePlatform(t *testing.T, srv *httptest.Server) {
	t.Helper()
	prevHTTP, prevHost, prevInsecure := auth.HTTPClientOverride, auth.PlatformHostOverride, client.InsecureTLS
	auth.HTTPClientOverride, auth.PlatformHostOverride, client.InsecureTLS = srv.Client(), strings.TrimPrefix(srv.URL, "https://"), true
	t.Cleanup(func() {
		auth.HTTPClientOverride, auth.PlatformHostOverride, client.InsecureTLS = prevHTTP, prevHost, prevInsecure
		auth.ResetSDKClient()
	})
}

// A daemon whose PW_API_KEY stopped working takes a credential into the one
// session given it, checked as that credential; new sessions keep the key.
func TestDaemonReauthenticateWithCredentialUnderAPIKey(t *testing.T) {
	rig := newClientTestRig(t)
	signInTestEnv(t)
	grantingPlatform(t, "pwoa_grace")
	t.Setenv("PW_API_KEY", "pwoa_expired")
	id := rig.newSession(t)
	reauth := func(credential string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(serverapi.ReauthRequest{Credential: credential})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/sessions/"+id+"/reauthenticate", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		rig.server.handler().ServeHTTP(out, req)
		return out
	}

	if out := reauth("pwoa_revoked"); out.Code != http.StatusUnauthorized {
		t.Errorf("a refused credential answered %d %s, want 401", out.Code, out.Body)
	}
	out := reauth("pwoa_grace")
	if out.Code != http.StatusOK {
		t.Fatalf("reauthenticate answered %d %s", out.Code, out.Body)
	}
	if body := out.Body.String(); !strings.Contains(body, "Re-authenticated as grace") || !strings.Contains(body, "New sessions still use the credential PW_API_KEY sets") {
		t.Errorf("message = %s, want the new identity and that new sessions keep PW_API_KEY", body)
	}
	agent := rig.server.get(id).agent
	if !agent.HoldsOwnCredential() {
		t.Error("the session does not hold the credential it was given")
	}
	if _, err := agent.CurrentClient().GetWhoami(t.Context()); err != nil {
		t.Errorf("the session's client was refused after reauthenticating: %v", err)
	}
	if err := rig.server.get(id).refuseForeignOwner(); err != nil {
		t.Errorf("the session refuses turns after taking its own credential: %v", err)
	}
	resolved, err := auth.GetSDKClient(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolved.GetWhoami(t.Context()); !isUnauthorizedError(err) {
		t.Errorf("new sessions' credential got %v, want PW_API_KEY's 401", err)
	}
}

// /usage in a session given its own key reads the key's organization, not the one the process's pinned credential is in.
func TestUsageOfASessionWithItsOwnCredentialAsksItsOrganization(t *testing.T) {
	cases := []struct {
		name     string
		pin      func(t *testing.T)
		model    string
		provider string
		wantPath string
	}{{
		name:     "PW_CONTEXT, an organization's provider",
		pin:      func(t *testing.T) { t.Setenv("PW_CONTEXT", "ada") },
		model:    "org:openai/gpt-test",
		wantPath: "/api/organizations/globex/ai-providers/openai/usage",
	}, {
		name:     "PW_API_KEY, a user's provider",
		pin:      func(t *testing.T) { t.Setenv("PW_API_KEY", "pwoa_ada") },
		model:    "grace:openai/gpt-test",
		provider: "grace",
		wantPath: "/api/organizations/globex/users/grace/ai-providers/openai/usage",
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			signInTestEnv(t)
			members := map[string]struct{ subject, org string }{
				"Bearer pwoa_ada":   {"user:ada", "acme"},
				"Bearer pwoa_grace": {"user:grace", "globex"},
			}
			var mu sync.Mutex
			var asked []string
			srv := authtest.NewTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				member, ok := members[r.Header.Get("Authorization")]
				if !ok {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/api/auth/whoami":
					_ = json.NewEncoder(w).Encode(member.subject)
				case r.URL.Path == "/api/auth/whoami/organization":
					_ = json.NewEncoder(w).Encode(member.org)
				case r.URL.Path == "/api/openai/v1/models":
					_ = json.NewEncoder(w).Encode(parallelworks.ModelsResponse{Object: "list", Data: []parallelworks.ModelEntry{{
						ID: tc.model, SupportsUsage: new(true), ProviderName: new("openai"), ProviderOwner: &tc.provider,
					}}})
				case strings.HasPrefix(r.URL.Path, "/api/organizations/"):
					mu.Lock()
					asked = append(asked, r.URL.Path)
					mu.Unlock()
					if !strings.HasPrefix(r.URL.Path, "/api/organizations/"+member.org+"/") {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					_ = json.NewEncoder(w).Encode(parallelworks.AiProviderUsage{Plan: new("team")})
				default:
					http.NotFound(w, r)
				}
			}))
			usePlatform(t, srv)
			host := strings.TrimPrefix(srv.URL, "https://")
			if err := auth.CreateOrUpdateCredentialsFile(&auth.CredentialFileFormat{
				CurrentIdentity: "ada",
				Identities: map[string]auth.Identity{"ada": {
					Server: host, Name: "ada", CanonicalName: "user:ada@" + host, Organization: "acme", Token: "pwoa_ada",
				}},
			}); err != nil {
				t.Fatal(err)
			}
			tc.pin(t)
			auth.ResetSDKClient()
			resolved, err := auth.GetSDKClient(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			agent := NewAgent(AgentConfig{Client: resolved, Model: tc.model, Workspace: t.TempDir(), DisableTools: true})
			t.Cleanup(func() { _ = agent.Close(t.Context()) })

			if _, err := agent.ReauthenticateWithCredential(t.Context(), "pwoa_grace"); err != nil {
				t.Fatal(err)
			}
			if !agent.HoldsOwnCredential() {
				t.Fatal("the session does not hold the key it was given")
			}
			out, err := agent.HandleSlashCommand(t.Context(), "usage", "")
			if err != nil {
				t.Fatalf("/usage: %v", err)
			}
			if !strings.Contains(out, "Provider usage (team plan)") {
				t.Errorf("/usage = %q, want the provider's usage", out)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(asked, []string{tc.wantPath}) {
				t.Errorf("/usage asked for %q, want %q alone", asked, tc.wantPath)
			}
		})
	}
}

// A refused PW_API_KEY names the variable and both ways out, not a generic sign-in failure.
func TestRefusedAPIKeyNamesTheEnvironment(t *testing.T) {
	setTestHome(t)
	signInTestEnv(t)
	t.Setenv("PW_API_KEY", "pwoa_expired")
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer model.Close()
	agent := NewAgent(AgentConfig{Client: parallelworks.NewClient(model.URL), Model: "o:p/m", Workspace: t.TempDir(), DisableTools: true})
	t.Cleanup(func() { _ = agent.Close(t.Context()) })
	skipModelMetadata(agent)
	_, err := agent.RunTurn(t.Context(), "hi")
	if err == nil || !strings.Contains(err.Error(), "The PW_API_KEY in piko's environment was refused by "+agent.CurrentClient().PlatformHost()) || !strings.Contains(err.Error(), "Restart pw piko with a valid PW_API_KEY, or without it") {
		t.Errorf("err = %v, want it to name PW_API_KEY and how to recover", err)
	}
}
