package code

import (
	"fmt"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestResumeSessionBackendFlag(t *testing.T) {
	installClaudeTestBinary(t)
	for _, model := range []string{"claude-code/opus", "owner:provider/model"} {
		for _, requested := range []string{"", "claude-code", "native"} {
			for _, saved := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/saved=%v", model, requested, saved), func(t *testing.T) {
					rig := newClientTestRig(t)
					installClaudeTestBinary(t)
					ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: model}, false, false)
					if err != nil {
						t.Fatal(err)
					}
					if err := ls.agent.saveHeader(); err != nil {
						t.Fatal(err)
					}
					if saved {
						rig.server.drop(ls.id, reasonOther)
					}
					if err := SaveLastModel("claude-code/haiku"); err != nil {
						t.Fatal(err)
					}
					spec := sessionSpec{backend: requested, resumeId: ls.id, workspace: rig.ws}
					detail, err := spec.open(t.Context(), newDaemonConn(rig.dial))
					mismatch := requested != "" && ((requested == "claude-code") != isClaudeModel(model))
					if mismatch {
						if err == nil || !strings.Contains(err.Error(), "but --backend=") {
							t.Fatalf("mismatched backend=%+v %v", detail, err)
						}
						if saved && rig.server.get(ls.id) != nil {
							t.Fatal("mismatched backend adopted the saved session")
						}
						return
					}
					if err != nil || detail.Model != model {
						t.Fatalf("resume=%+v error=%v", detail, err)
					}
				})
			}
		}
	}
}

func TestResumePickerBackendFlag(t *testing.T) {
	installClaudeTestBinary(t)
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	claude, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/opus"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	nativeID := rig.newSession(t)
	runner := rig.runner(t, nativeID)
	runner.mu.Lock()
	runner.resumeBackend = "claude-code"
	runner.mu.Unlock()
	if err := runner.CanResumeSession(nativeID); err == nil {
		t.Fatal("picker accepted a conflicting backend")
	}
	if _, err := runner.ResumeSession(t.Context(), nativeID, false); err == nil {
		t.Fatal("resume bypassed the backend check")
	}
	if err := runner.CanResumeSession(claude.id); err != nil {
		t.Fatal(err)
	}
	resumed, err := runner.ResumeSession(t.Context(), claude.id, false)
	if err != nil {
		t.Fatal(err)
	}
	resumed.StartFeed()
	if runner.Model() != "claude-code/opus" || runner.requestedResumeBackend() != "" {
		t.Fatalf("model=%s pending backend=%s", runner.Model(), runner.requestedResumeBackend())
	}
	if err := runner.CanResumeSession(nativeID); err != nil {
		t.Fatalf("initial flag constrained later /resume: %v", err)
	}
}
