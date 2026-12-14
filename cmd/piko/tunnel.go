package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/parallelworks/piko/host"
	"github.com/parallelworks/piko/tunnel"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

var _ host.TunnelCredentialSource = (*platform)(nil)

// The selected context may change between reads, so take the host and token from the same client.
func (p *platform) TunnelCredential() (string, string, func(context.Context) (string, error), error) {
	client, err := p.selectedClient()
	if err != nil {
		return "", "", nil, err
	}
	var credential string
	switch auth := client.Auth().(type) {
	case *platformTokenAuth:
		if auth.oauth != nil {
			key, ok := p.IdentityFingerprint(client)
			if !ok {
				return "", "", nil, parallelworks.ErrSignInExpired
			}
			return auth.oauth.PlatformHost(), "oauth\x00" + key, auth.oauth.Token, nil
		}
		id, err := auth.account.current()
		if err != nil || len(id.OAuth) != 0 {
			return "", "", nil, parallelworks.ErrSignInExpired
		}
		credential = id.Token
	case *parallelworks.BasicAuth:
		credential = auth.Username
	case *parallelworks.BearerAuth:
		credential = auth.Token
	}
	if credential == "" {
		return "", "", nil, parallelworks.ErrNoCredentials
	}
	digest := sha256.Sum256([]byte(credential))
	return client.PlatformHost(), "static\x00" + hex.EncodeToString(digest[:]), tunnel.StaticToken(credential), nil
}
