package code

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowPreloadedSkillsFollowReloadedDefinitions(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		for _, owner := range []string{"main", "child"} {
			for _, change := range []string{"edited", "model-disabled", "removed"} {
				t.Run(backend+"/"+owner+"/"+change, func(t *testing.T) {
					var parents, children, phase atomic.Int32
					var taskID atomic.Value
					var skillDir string
					rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
						child := strings.Contains(request.Body, "You are a subagent handling one delegated task.")
						if owner == "main" || child {
							if child {
								children.Add(1)
							} else {
								parents.Add(1)
							}
							assert.Contains(t, request.Body, "retained-preload-specialization")
							if phase.Load() == 0 {
								assert.Contains(t, request.Body, "initial-preloaded-skill-evidence")
							} else {
								assert.NotContains(t, request.Body, "initial-preloaded-skill-evidence")
								if change == "edited" {
									assert.Contains(t, request.Body, "updated-preloaded-skill-evidence")
								}
								assert.Contains(t, request.Body, "preload-aware-report")
							}
							return workflowReply{Text: "preload-aware-report"}
						}
						assert.NotContains(t, request.Body, "initial-preloaded-skill-evidence")
						assert.NotContains(t, request.Body, "updated-preloaded-skill-evidence")
						if parents.Add(1)%2 == 1 {
							if phase.Load() == 0 {
								return workflowReply{Tool: "Task", Arguments: `{"description":"Preload specialist","prompt":"follow your specialized guidance","subagent_type":"preloader","background":false}`}
							}
							id, _ := taskID.Load().(string)
							return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"continue using current guidance","background":false}`, id)}
						}
						return workflowReply{Text: "preload report acknowledged"}
					}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
						skillDir = writeSkill(t, filepath.Join(rig.home, ".agents", "skills"), "domain", "initial-preloaded-skill-evidence")
						request.AgentsJSON = `{"preloader":{"description":"Preloaded specialist","prompt":"retained-preload-specialization","tools":["ReadFile"],"skills":["domain"]}}`
						if owner == "main" {
							request.Agent = "preloader"
						}
					})
					runner := rig.runner(t, ls.id)
					drainTurn(t, runner.RunTurnStreaming(t.Context(), "Start the specialized work", nil))
					awaitTurnsSettled(t, ls)
					if owner == "child" {
						tasks := ls.agent.Subagents()
						require.Len(t, tasks, 1)
						taskID.Store(tasks[0].ID)
					}
					switch change {
					case "edited":
						writeSkill(t, filepath.Dir(skillDir), "domain", "updated-preloaded-skill-evidence")
					case "model-disabled":
						writeSkill(t, filepath.Dir(skillDir), "domain", "---\ndisable-model-invocation: true\n---\ninitial-preloaded-skill-evidence")
					case "removed":
						require.NoError(t, os.Remove(filepath.Join(skillDir, "SKILL.md")))
					}
					out, err := runner.HandleSlashCommand(t.Context(), "skills", "reload")
					require.NoError(t, err)
					require.Contains(t, out, "Reloaded")
					phase.Store(1)
					drainTurn(t, runner.RunTurnStreaming(t.Context(), "Continue after reloading guidance", nil))
					awaitTurnsSettled(t, ls)
					if owner == "main" {
						require.EqualValues(t, 2, parents.Load())
						require.Zero(t, children.Load())
					} else {
						require.EqualValues(t, 4, parents.Load())
						require.EqualValues(t, 2, children.Load())
						require.Len(t, ls.agent.Subagents(), 1)
					}
					input, output := ls.agent.UsageTokens()
					require.EqualValues(t, 20*(parents.Load()+children.Load()), input+output)
				})
			}
		}
	}
}

func TestPreloadedSkillsRefreshWhenASkillChangePrecedesRegistration(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	writeSkill(t, filepath.Join(home, ".agents", "skills"), "domain", "registration-preload-evidence !`printf x >> registration-runs.txt`")
	root := NewAgent(AgentConfig{Workspace: ws, DefsWorkspace: ws, Mode: permissions.ModeBypass, Skills: loadSkills(ws)})
	frame := func(id string) *Agent {
		child := root.newChildAgent(root, childSpec{taskId: id, model: "glm-4.6", workspace: ws, mode: permissions.ModeBypass, ceiling: permissions.ModeBypass})
		child.setPromptFraming(t.Context(), "", []string{"domain"})
		return child
	}
	runs := func() string {
		data, err := os.ReadFile(filepath.Join(ws, "registration-runs.txt"))
		require.NoError(t, err)
		return string(data)
	}

	steady := frame("task-1")
	require.True(t, root.registerSubagent(t.Context(), "task-1", steady, func() {}, root.currentSubagentEpoch()))
	require.Contains(t, steady.snapshotMessages()[0].Content, "registration-preload-evidence")
	require.Equal(t, "x", runs())

	raced := frame("task-2")
	require.Equal(t, "xx", runs())
	out, err := root.HandleSlashCommand(t.Context(), "skills", "disable domain")
	require.NoError(t, err)
	require.Contains(t, out, "Disabled skill")
	require.True(t, root.registerSubagent(t.Context(), "task-2", raced, func() {}, root.currentSubagentEpoch()))
	require.NotContains(t, raced.snapshotMessages()[0].Content, "registration-preload-evidence")
	require.NotContains(t, steady.snapshotMessages()[0].Content, "registration-preload-evidence")
	require.Equal(t, "xx", runs())
}
