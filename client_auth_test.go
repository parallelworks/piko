package piko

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

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/host/hosttest"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// signInPlatform is a platform that records the bearer token each API request sends.
type signInPlatform struct {
	*hosttest.Platform
	mu   sync.Mutex
	seen []string
}

// newSignInPlatform is the platform this process signs in to, with token.
func newSignInPlatform(t *testing.T, token string) *signInPlatform {
	t.Helper()
	p := &signInPlatform{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r.Header.Get("Authorization"))
		p.mu.Unlock()
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	p.Platform = hosttest.NewPlatform(srv, token)
	hosttest.UsePlatform(t, p.Platform)
	return p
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
	browser []host.BrowserPrompt
	device  []host.DeviceCodePrompt
}

func (r *signInRecorder) BrowserURL(p host.BrowserPrompt)    { r.browser = append(r.browser, p) }
func (r *signInRecorder) DeviceCode(p host.DeviceCodePrompt) { r.device = append(r.device, p) }

// refuseSignIn fails t if anything signs in.
func refuseSignIn(t *testing.T, why string) func(context.Context, host.SignInPrompt) (string, error) {
	return func(context.Context, host.SignInPrompt) (string, error) {
		t.Error(why)
		return "", nil
	}
}

// /auth signs in through the host, and the TUI's runner and the daemon's session both send the new sign-in's token
// afterwards, without a restart.
func TestClientRunnerSignInSwitchesTheSessionToTheNewLogin(t *testing.T) {
	rig := newClientTestRig(t)
	platform := newSignInPlatform(t, "pwoa_ada")
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	platform.SignInWith = func(_ context.Context, prompt host.SignInPrompt) (string, error) {
		fmt.Fprintf(prompt, "Could not open a browser, so signing in with a code instead.\n")
		prompt.DeviceCode(host.DeviceCodePrompt{Host: "platform.test", VerificationUri: "https://platform.test/device", UserCode: "BCDF-GHJK"})
		platform.Resolve("pwoa_grace")
		return "grace", nil
	}

	var out signInRecorder
	msg, err := runner.SignIn(t.Context(), &out)
	if err != nil {
		t.Fatal(err)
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
	platform := newSignInPlatform(t, "pwoa_ada")
	id := rig.newSession(t)

	t.Run("host that can't sign in through the browser", func(t *testing.T) {
		platform.SignInWith = func(context.Context, host.SignInPrompt) (string, error) {
			return "", fmt.Errorf("%w: a platform administrator turned off signing in through the pw CLI", host.ErrPasteSignIn)
		}
		_, err := rig.runner(t, id).SignIn(t.Context(), &signInRecorder{})
		if !errors.Is(err, host.ErrPasteSignIn) || !strings.Contains(err.Error(), "administrator turned off") {
			t.Fatalf("err = %v, want the host's ErrPasteSignIn as it said it", err)
		}
	})

	t.Run("attached to a remote resource", func(t *testing.T) {
		platform.SignInWith = refuseSignIn(t, "signed in on this machine for a session whose resource keeps its own sign-in")
		runner, _, err := NewClientRunner(t.Context(), rig.dial, rig.sdk, id, rig.ws, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(runner.Close)
		if _, err := runner.SignIn(t.Context(), &signInRecorder{}); !errors.Is(err, host.ErrPasteSignIn) {
			t.Fatalf("err = %v, want ErrPasteSignIn", err)
		}
	})
}

// /auth before the first prompt has no daemon session to tell; the session created later reads the store itself.
func TestClientRunnerSignInBeforeTheSessionExists(t *testing.T) {
	rig := newClientTestRig(t)
	platform := newSignInPlatform(t, "pwoa_ada")
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, false)
	t.Cleanup(runner.Close)
	platform.SignInWith = func(context.Context, host.SignInPrompt) (string, error) {
		platform.Resolve("pwoa_grace")
		return "grace", nil
	}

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
	platform := newSignInPlatform(t, "pwoa_ada")
	id := rig.newSession(t)
	runner := rig.runner(t, id)
	platform.SignInWith = refuseSignIn(t, "signed in although the environment picks the session's credential")

	for _, override := range []string{"PW_API_KEY", "PW_CONTEXT", "--context"} {
		t.Run(override, func(t *testing.T) {
			platform.Pin = override
			if _, err := runner.SignIn(t.Context(), &signInRecorder{}); err == nil || !strings.Contains(err.Error(), override+" sets the credential") {
				t.Errorf("SignIn err = %v, want it to name %s", err, override)
			}
			if _, err := runner.ReauthenticateWithCredential(t.Context(), "pwt_grace"); err == nil || !strings.Contains(err.Error(), override+" sets the credential") {
				t.Errorf("ReauthenticateWithCredential err = %v, want it to name %s", err, override)
			}
		})
	}
	if saved := platform.Saved(); len(saved) != 0 {
		t.Errorf("saved %q, want nothing", saved)
	}
}

// `pw piko attach` before the first prompt has no session on the resource to hand a credential to.
func TestClientRunnerAttachSignInBeforeTheSessionExists(t *testing.T) {
	rig := newClientTestRig(t)
	platform := newSignInPlatform(t, "pwoa_ada")
	platform.SignInWith = refuseSignIn(t, "signed in on this machine for a session whose resource keeps its own sign-in")
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws}, rig.ws, true)
	t.Cleanup(runner.Close)

	if _, err := runner.SignIn(t.Context(), &signInRecorder{}); !errors.Is(err, errSignInOnResource) {
		t.Errorf("SignIn err = %v, want it to send the person to the resource", err)
	}
	if _, err := runner.ReauthenticateWithCredential(t.Context(), "pwt_grace"); !errors.Is(err, errSignInOnResource) {
		t.Errorf("ReauthenticateWithCredential err = %v, want it to send the person to the resource", err)
	}
	if saved := platform.Saved(); len(saved) != 0 {
		t.Errorf("saved %q, want nothing", saved)
	}
}

// grantingPlatform answers whoami for token alone and refuses every other credential; this process resolves resolved.
func grantingPlatform(t *testing.T, token, resolved string) *hosttest.Platform {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	t.Cleanup(srv.Close)
	platform := hosttest.NewPlatform(srv, resolved)
	hosttest.UsePlatform(t, platform)
	return platform
}

// A daemon whose PW_API_KEY stopped working takes a credential into the one
// session given it, checked as that credential; new sessions keep the key.
func TestDaemonReauthenticateWithCredentialUnderAPIKey(t *testing.T) {
	rig := newClientTestRig(t)
	grantingPlatform(t, "pwoa_grace", "pwoa_expired").Pin = "PW_API_KEY"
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
	resolved, err := host.Current().Client(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolved.GetWhoami(t.Context()); !isUnauthorizedError(err) {
		t.Errorf("new sessions' credential got %v, want PW_API_KEY's 401", err)
	}
}

// /usage in a session given its own key reads the key's organization, not the one the process's pinned credential is in.
func TestUsageOfASessionWithItsOwnCredentialAsksItsOrganization(t *testing.T) {
	observed := time.Date(2026, time.July, 19, 12, 30, 0, 0, time.UTC)
	cases := []struct {
		name     string
		pin      string
		model    string
		provider string
		wantPath string
	}{{
		name:     "PW_CONTEXT, an organization's provider",
		pin:      "PW_CONTEXT",
		model:    "org:openai/gpt-test",
		wantPath: "/api/organizations/globex/ai-providers/openai/usage",
	}, {
		name:     "PW_API_KEY, a user's provider",
		pin:      "PW_API_KEY",
		model:    "grace:openai/gpt-test",
		provider: "grace",
		wantPath: "/api/organizations/globex/users/grace/ai-providers/openai/usage",
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setTestHome(t)
			members := map[string]struct{ subject, org string }{
				"Bearer pwoa_ada":   {"user:ada", "acme"},
				"Bearer pwoa_grace": {"user:grace", "globex"},
			}
			var mu sync.Mutex
			var asked []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
					_ = json.NewEncoder(w).Encode(parallelworks.AiProviderUsage{Plan: new("team"), ObservedAt: &observed})
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			platform := hosttest.NewPlatform(srv, "pwoa_ada")
			platform.Pin = tc.pin
			hosttest.UsePlatform(t, platform)
			resolved, err := host.Current().Client(t.Context())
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
			ctx, answer := withCommandAnswer(t.Context())
			out, err := agent.HandleSlashCommand(ctx, "usage", "")
			if err != nil {
				t.Fatalf("/usage: %v", err)
			}
			if answer.Usage == nil || answer.Usage.FetchedAt == nil || !answer.Usage.FetchedAt.Equal(observed) || answer.Cached {
				t.Errorf("/usage = %+v, want provider observation time %v without daemon caching", answer, observed)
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
	hosttest.UsePlatform(t, &hosttest.Platform{Pin: "PW_API_KEY"})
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
