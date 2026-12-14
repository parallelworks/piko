package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestTunnelCredentialKeepsTheLoginAcrossRedials(t *testing.T) {
	p := testPlatform(t)
	id := platformLoginID()
	savePlatformIdentity(t, "work", id)
	*p.platformHost = "https://PLATFORM.test:443/"
	server, key, token, err := p.TunnelCredential()
	if err != nil || server != id.Server || key == "" || token == nil {
		t.Fatalf("missing bound sign-in: %v", err)
	}
	id.Token = "pwoa_renewed"
	savePlatformIdentity(t, "work", id)
	if got, err := token(t.Context()); err != nil || got != id.Token {
		t.Fatal("redial did not read the renewed token")
	}
	if _, next, _, err := p.TunnelCredential(); err != nil || next != key {
		t.Fatal("renewal changed the retry key")
	}
	id.OAuth = json.RawMessage(`{"clientId":"pw-cli","signInId":"replacement","expiresAt":"2099-01-01T00:00:00Z"}`)
	id.Token = "pwoa_replaced"
	savePlatformIdentity(t, "work", id)
	if value, err := token(t.Context()); !errors.Is(err, parallelworks.ErrSignInExpired) || value != "" {
		t.Fatal("old tunnel adopted the replacement login")
	}
	if _, next, _, err := p.TunnelCredential(); err != nil || next == key {
		t.Fatal("replacement kept the previous retry key")
	}
}

func TestTunnelCredentialRejectsChangesBeforeDial(t *testing.T) {
	p := testPlatform(t)
	id := platformLoginID()
	savePlatformIdentity(t, "work", id)
	server, _, token, err := p.TunnelCredential()
	if err != nil || server != id.Server || token == nil {
		t.Fatal("missing bound credential")
	}
	changed := id
	changed.Server, changed.Token = "second.test", "pwoa_second"
	for _, replacement := range []parallelworks.Identity{
		changed,
		{Server: id.Server, Token: id.Token},
		{Server: id.Server, ApiKey: "test-key"},
	} {
		savePlatformIdentity(t, "work", replacement)
		if value, err := token(t.Context()); err == nil || value != "" {
			t.Fatal("accepted a replacement credential between selection and dial")
		}
	}
}

func TestTunnelCredentialDoesNotFallBackToSavedToken(t *testing.T) {
	p := testPlatform(t)
	id := platformLoginID()
	savePlatformIdentity(t, "work", id)
	*p.platformHost = "other.test"
	if _, _, token, err := p.TunnelCredential(); err == nil || token != nil {
		t.Fatal("OAuth override permitted a different platform")
	}
	*p.platformHost = ""
	for _, invalid := range []parallelworks.Identity{
		{Server: id.Server, Token: id.Token, OAuth: json.RawMessage(`null`)},
		{Server: id.Server, Token: id.Token, OAuth: json.RawMessage(`{"signInId":"login1","clientId":"invalid"}`)},
		{Server: id.Server, Token: id.Token, Workload: json.RawMessage(`{"clientId":"agent"}`)},
	} {
		savePlatformIdentity(t, "work", invalid)
		if _, _, token, err := p.TunnelCredential(); err == nil || token != nil {
			t.Fatal("invalid sign-in permitted a saved token fallback")
		}
	}
}

func TestTunnelCredentialKeepsStaticOverride(t *testing.T) {
	p := testPlatform(t)
	*p.platformHost = "https://override.test:8443/"
	for _, id := range []parallelworks.Identity{{Server: "first.test", ApiKey: "test-key"}, {Server: "first.test", Token: "pwoa_static"}} {
		savePlatformIdentity(t, "work", id)
		server, key, token, err := p.TunnelCredential()
		if err != nil || server != "override.test:8443" || key == "" || strings.Contains(key, id.Credential()) || token == nil {
			t.Fatal("static credential ignored its override or appeared in its key")
		}
		savePlatformIdentity(t, "work", platformLoginID())
		if got, err := token(t.Context()); err != nil || got != id.Credential() {
			t.Fatal("static link picked up a different credential")
		}
	}
}
