package code

import (
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/host/hosttest"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

// Each session build, model list and tunnel serve gets the client, and so the connections, the daemon already has while
// the credential it resolves holds, and a credential another shell saves or selects reaches the next one.
func TestDaemonPlatformClientKeepsItsClientUntilTheCredentialChanges(t *testing.T) {
	setTestHome(t)
	platform := &hosttest.Platform{URL: "https://platform.test"}
	platform.Resolve("pwt_ada")
	hosttest.UsePlatform(t, platform)
	s := &appServer{newClient: daemonPlatformClient(t.Context())}

	first := s.sdkClient()
	if second := s.sdkClient(); second != first {
		t.Error("the daemon built a new platform client although the credential it resolves is unchanged")
	}

	platform.Resolve("pwoa_grace")
	signedIn := s.sdkClient()
	if bearer, ok := signedIn.Auth().(*parallelworks.BearerAuth); !ok || bearer.Token != "pwoa_grace" {
		t.Errorf("the daemon's client sends %#v after another shell signed in, want the new sign-in", signedIn.Auth())
	}
}
