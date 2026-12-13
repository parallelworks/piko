package code

import (
	"errors"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
)

// A saved org model with no saved allocation must not lock the local client out
// at session creation: the TUI prompts for an allocation before the first turn.
// A remote client has no such prompt, so it is still refused.
func TestCreateSessionOrgModelWithoutAllocation(t *testing.T) {
	s, _ := newTestServer(t)
	noSaveErr(t, settings.SaveCodeModel("org:provider/model"))
	req := serverapi.CreateSessionRequest{Workspace: t.TempDir()}

	if _, err := s.createSession(NewSessionId(), req, false, false); err != nil {
		t.Fatalf("local create with a saved org model and no allocation: %v", err)
	}
	if _, err := s.createSession(NewSessionId(), req, false, true); !errors.Is(err, errInvalidRequest) {
		t.Fatalf("remote create without an allocation: err = %v, want errInvalidRequest", err)
	}

	withAllocation := req
	withAllocation.Allocation = "research"
	if _, err := s.createSession(NewSessionId(), withAllocation, false, true); err != nil {
		t.Fatalf("remote create with an allocation: %v", err)
	}
}
