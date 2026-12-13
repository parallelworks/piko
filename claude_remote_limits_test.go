package code

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/testwait"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/stretchr/testify/require"
)

// A remote turn runs without the owner's saved allow rules, and its approvals save no rule but may open a directory for the session, on both backends.
func TestWorkflowRemoteTurnWithholdsSavedRulesAndStandingGrants(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			outside, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			evidence := filepath.Join(outside, "evidence.txt")
			require.NoError(t, os.WriteFile(evidence, []byte("outside evidence"), 0o600))
			var turns atomic.Int32
			rig, ls := workflowRig(t, backend, func(workflowRequest) workflowReply {
				switch turns.Add(1) {
				case 1:
					return workflowReply{Tool: "Bash", Arguments: `{"command":"touch local.txt"}`}
				case 2:
					return workflowReply{Text: "local file made"}
				case 3:
					return workflowReply{Tool: "Bash", Arguments: `{"command":"touch remote.txt"}`}
				case 4:
					return workflowReply{Tool: "ReadFile", Arguments: fmt.Sprintf(`{"path":%q}`, evidence)}
				case 5:
					return workflowReply{Tool: "Bash", Arguments: `{"command":"touch again.txt"}`}
				default:
					return workflowReply{Text: "remote work answered"}
				}
			}, savedAllowRule(t, "Bash(touch local.txt)"))
			ls.agent.engine.SetMode(permissions.ModeAcceptEdits)
			ls.agent.SetRemoteControl(true)

			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Make the local file", nil))
			awaitTurnsSettled(t, ls)
			require.FileExists(t, filepath.Join(rig.ws, "local.txt"), "a local turn keeps the saved allow rule")
			require.Empty(t, ls.pendingApprovals())

			status, body := remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/messages", serverapi.MessageRequest{Text: "Make the remote files"})
			require.Equal(t, http.StatusOK, status, "%s", body)
			approval := awaitApproval(t, ls, "Bash", "touch remote.txt")
			require.NoFileExists(t, filepath.Join(rig.ws, "remote.txt"), "a remote turn must not run on the saved allow rule")
			status, body = remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/approvals/"+approval.Id, serverapi.ApprovalAnswer{Allowed: true, AllowRules: []string{"Bash(touch:*)"}})
			require.Equal(t, http.StatusNoContent, status, "%s", body)

			approval = awaitApproval(t, ls, "ReadFile", "ReadFile "+evidence)
			require.FileExists(t, filepath.Join(rig.ws, "remote.txt"))
			require.Equal(t, &serverapi.AllowedDirectory{Path: outside, Subtree: true}, approval.AllowDir, "the approval names the directory it would open")
			status, body = remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/approvals/"+approval.Id, serverapi.ApprovalAnswer{Allowed: true, AllowDir: true})
			require.Equal(t, http.StatusNoContent, status, "%s", body)

			approval = awaitApproval(t, ls, "Bash", "touch again.txt")
			status, body = remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/approvals/"+approval.Id, serverapi.ApprovalAnswer{DenyMessage: "not this one"})
			require.Equal(t, http.StatusNoContent, status, "%s", body)
			testwait.Within(t, 15*time.Second, "the remote turn to finish", func() bool { return turns.Load() == 6 && !ls.goalBusy() })
			require.NotContains(t, rawAllowRules(ls.agent), "Bash(touch:*)", "a remote approval must not save allow rules")
			require.True(t, ls.agent.approvedReadDirs.contains(evidence), "a remote approval opens its directory for the session")
			require.Equal(t, []serverapi.AllowedDirectory{{Path: outside, Subtree: true}}, ls.stateSnapshot().AllowedDirs, "the session lists what the approval opened")
		})
	}
}

// A remote origin cannot raise the mode past the ceiling, and a session the owner widened past it refuses remote messages and mode changes, on both backends.
func TestWorkflowSessionAboveTheRemoteCeilingRefusesRemoteDrive(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns atomic.Int32
			rig, ls := workflowRig(t, backend, func(workflowRequest) workflowReply {
				turns.Add(1)
				return workflowReply{Text: "should not run"}
			})
			ls.agent.engine.SetMode(permissions.ModeAcceptEdits)
			ls.agent.SetRemoteControl(true)

			bypass := permissions.ModeBypass.String()
			status, body := remoteRequest(t, rig, http.MethodPatch, "/v1/sessions/"+ls.id+"/settings", serverapi.SessionSettingsPatch{PermissionMode: &bypass})
			requireAboveRemoteCeiling(t, status, body)
			require.Equal(t, permissions.ModeAcceptEdits, ls.agent.engine.Mode())

			ls.agent.engine.SetMode(permissions.ModeBypass)
			readOnly := permissions.ModeReadOnly.String()
			status, body = remoteRequest(t, rig, http.MethodPatch, "/v1/sessions/"+ls.id+"/settings", serverapi.SessionSettingsPatch{PermissionMode: &readOnly})
			requireAboveRemoteCeiling(t, status, body)
			require.Equal(t, permissions.ModeBypass, ls.agent.engine.Mode())
			status, body = remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/messages", serverapi.MessageRequest{Text: "drive the bypass session"})
			requireAboveRemoteCeiling(t, status, body)
			require.Zero(t, turns.Load())
		})
	}
}

// Remote direction into a turn the terminal started takes away the saved allow rules for the rest of that turn, on both backends.
func TestWorkflowRemoteDirectionWithholdsSavedRulesFromTheRunningTurn(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var turns atomic.Int32
			steered := make(chan struct{})
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				switch turns.Add(1) {
				case 1:
					select {
					case <-steered:
					case <-request.Context.Done():
					}
					return workflowReply{Tool: "Bash", Arguments: `{"command":"touch steered.txt"}`}
				default:
					return workflowReply{Text: "steered work answered"}
				}
			}, savedAllowRule(t, "Bash(touch:*)"))
			ls.agent.engine.SetMode(permissions.ModeAcceptEdits)
			ls.agent.SetRemoteControl(true)

			stream := rig.runner(t, ls.id).RunTurnStreaming(t.Context(), "Start the local work", nil)
			testwait.Within(t, 15*time.Second, "the local turn to reach the model", func() bool { return turns.Load() == 1 })
			status, body := remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/direction", serverapi.DirectionRequest{Text: "also touch steered.txt"})
			require.Equal(t, http.StatusOK, status, "%s", body)
			require.Contains(t, string(body), `"delivered":true`)
			close(steered)

			approval := awaitApproval(t, ls, "Bash", "touch steered.txt")
			require.NoFileExists(t, filepath.Join(rig.ws, "steered.txt"), "a remotely steered turn must not run on the saved allow rule")
			status, body = remoteRequest(t, rig, http.MethodPost, "/v1/sessions/"+ls.id+"/approvals/"+approval.Id, serverapi.ApprovalAnswer{DenyMessage: "not this one"})
			require.Equal(t, http.StatusNoContent, status, "%s", body)
			drainTurn(t, stream)
			awaitTurnsSettled(t, ls)
		})
	}
}

func savedAllowRule(t *testing.T, rule string) func(*clientTestRig, *serverapi.CreateSessionRequest) {
	return func(*clientTestRig, *serverapi.CreateSessionRequest) {
		noSaveErr(t, settings.UpdateCodeRules("allow", func([]string) []string { return []string{rule} }))
	}
}

func awaitApproval(t *testing.T, ls *liveSession, tool, command string) serverapi.ApprovalRequest {
	t.Helper()
	var approvals []serverapi.ApprovalRequest
	testwait.Within(t, 15*time.Second, "an approval for "+command, func() bool {
		approvals = ls.pendingApprovals()
		return len(approvals) > 0 && approvals[0].Tool == tool && approvals[0].Command == command
	})
	return approvals[0]
}

func requireAboveRemoteCeiling(t *testing.T, status int, body []byte) {
	t.Helper()
	require.Equal(t, http.StatusForbidden, status, "%s", body)
	require.Contains(t, string(body), "above_remote_ceiling")
}
