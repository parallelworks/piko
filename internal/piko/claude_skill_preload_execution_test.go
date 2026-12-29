package piko

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowPreloadedSkillTrustAndExplicitRefresh(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		for _, shellDisabled := range []bool{false, true} {
			t.Run(backend+"/"+map[bool]string{false: "shell enabled", true: "shell disabled"}[shellDisabled], func(t *testing.T) {
				var phase, requests atomic.Int32
				var skillDir string
				rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
					requests.Add(1)
					assert.Contains(t, request.Body, "stable-preload-role-framing")
					current := phase.Load()
					if current == 4 {
						assert.NotContains(t, request.Body, "preload-static-instructions")
					} else {
						assert.Contains(t, request.Body, "preload-static-instructions")
					}
					trusted := current == 1 || current == 2 || current == 3 || current == 5
					if trusted && !shellDisabled {
						assert.Contains(t, request.Body, "fresh-preload-shell-evidence")
					} else {
						assert.NotContains(t, request.Body, "fresh-preload-shell-evidence")
					}
					if current == 0 || current == 6 {
						assert.Contains(t, request.Body, "is untrusted")
					}
					return workflowReply{Text: "preload-execution-report"}
				}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
					skillDir = writeSkill(t, filepath.Join(rig.ws, ".agents", "skills"), "domain", "preload-static-instructions. !`printf x >> preload-runs.txt; printf fresh-preload-shell-evidence`")
					require.NoError(t, os.WriteFile(filepath.Join(skillDir, "resource.txt"), []byte("original resource"), 0o600))
					writeSkill(t, filepath.Join(rig.home, ".agents", "skills"), "auxiliary", "!`printf x >> auxiliary-runs.txt`")
					testhome.WriteJSON(t, filepath.Join(rig.home, ".config", "pw", "code.json"), map[string]any{"disableSkillShellExecution": shellDisabled})
					require.NoError(t, settings.SaveWorkspaceSettingsTrust(fspath.Canonicalize(rig.ws), true))
					request.Agent = "preloader"
					request.AgentsJSON = `{"preloader":{"description":"Preload execution specialist","prompt":"stable-preload-role-framing","tools":["ReadFile"],"skills":["domain","auxiliary"]}}`
				})
				runner := rig.runner(t, ls.id)
				counter := filepath.Join(rig.ws, "preload-runs.txt")
				turn := func(stage int32) {
					phase.Store(stage)
					drainTurn(t, runner.RunTurnStreaming(t.Context(), "Continue with current preload state", nil))
					awaitTurnsSettled(t, ls)
					require.False(t, ls.agent.skillRuntime.IsActive("domain"))
				}
				auxiliaryRuns := "x"
				command := func(args string) {
					_, err := runner.HandleSlashCommand(t.Context(), "skills", args)
					require.NoError(t, err)
					if args == "reload" {
						auxiliaryRuns += "x"
					}
					auxiliary := filepath.Join(rig.ws, "auxiliary-runs.txt")
					if shellDisabled {
						require.NoFileExists(t, auxiliary)
					} else {
						data, err := os.ReadFile(auxiliary)
						require.NoError(t, err)
						require.Equal(t, auxiliaryRuns, string(data))
					}
				}
				assertRuns := func(expected string) {
					if shellDisabled || expected == "" {
						require.NoFileExists(t, counter)
						return
					}
					data, err := os.ReadFile(counter)
					require.NoError(t, err)
					require.Equal(t, expected, string(data))
				}
				turn(0)
				assertRuns("")
				command("trust domain")
				turn(1)
				assertRuns("x")
				ls.agent.rebuildSystemPrompt(t.Context())
				ls.agent.rebuildSystemPrompt(t.Context())
				assertRuns("x")
				command("reload")
				turn(2)
				assertRuns("xx")
				command("untrust domain")
				turn(6)
				assertRuns("xx")
				command("trust domain")
				turn(3)
				assertRuns("xxx")
				command("disable domain")
				turn(4)
				assertRuns("xxx")
				command("enable domain")
				turn(5)
				assertRuns("xxxx")
				require.NoError(t, os.WriteFile(filepath.Join(skillDir, "resource.txt"), []byte("changed resource"), 0o600))
				command("reload")
				turn(6)
				assertRuns("xxxx")
				command("trust domain")
				turn(3)
				assertRuns("xxxxx")
				writeSkill(t, filepath.Dir(skillDir), "domain", "changed body. preload-static-instructions. !`printf x >> preload-runs.txt; printf fresh-preload-shell-evidence`")
				command("reload")
				turn(6)
				assertRuns("xxxxx")
				require.EqualValues(t, 10, requests.Load())
				input, output := ls.agent.UsageTokens()
				require.EqualValues(t, 200, input+output)
			})
		}
	}
}
