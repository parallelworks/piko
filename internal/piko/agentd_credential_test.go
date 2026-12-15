package piko

import (
	"context"
	"testing"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/host/hosttest"
	"github.com/parallelworks/piko/tunnel"
)

type tunnelSourceHost struct {
	host.Host
	err error
}

func (h *tunnelSourceHost) TunnelCredential() (string, string, func(context.Context) (string, error), error) {
	return "https://bound.test:8443/", "login", tunnel.StaticToken("pwoa_bound"), h.err
}

func TestAgentdLinkUsesBoundCredentialOrFailsClosed(t *testing.T) {
	t.Setenv("PW_CREDENTIALS_DIR", t.TempDir())
	t.Setenv("PW_API_KEY", "pwoa_legacy")
	hosttest.UsePlatform(t, &hosttest.Platform{PlatformHost: "legacy.test"})
	legacy, err := resolveAgentdLink()
	if err != nil || legacy.host != "legacy.test" {
		t.Fatal("embedded host lost its static override")
	}
	h := &tunnelSourceHost{Host: host.Current()}
	host.Set(h)
	link, err := resolveAgentdLink()
	if err != nil || link.host != "bound.test:8443" || link.token == nil {
		t.Fatal("tunnel did not use the bound platform")
	}
	if got, err := link.token(t.Context()); err != nil || got != "pwoa_bound" {
		t.Fatal("tunnel did not use the bound token")
	}
	h.err = host.ErrSignInExpired
	if failed, err := resolveAgentdLink(); err == nil || failed.token != nil {
		t.Fatal("tunnel fell back after credential resolution failed")
	}
}
