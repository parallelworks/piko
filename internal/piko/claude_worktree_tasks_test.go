package piko

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/gitrepo"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func taskFixtureGit(t *testing.T, workspace string, args ...string) string {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", workspace}, args...)...).CombinedOutput()
	require.NoError(t, err, "%s", output)
	return strings.TrimSpace(string(output))
}

func cleanupWorkflowWorktrees(t *testing.T, ls *liveSession, workspace, known string) {
	t.Helper()
	dirs := map[string]bool{}
	if known != "" {
		dirs[known] = true
	}
	ls.agent.subagentsMu.Lock()
	for _, wt := range ls.agent.subagentWorktrees {
		dirs[wt.dir] = true
	}
	ls.agent.subagentsMu.Unlock()
	ls.server.shutdownAll("other")
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	defer cancel()
	for dir := range dirs {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		}
		if !isSubagentWorktreePath(dir) || gitrepo.Root(ctx, subagentWorktreeSource(dir)) != gitrepo.Root(ctx, workspace) {
			t.Errorf("refusing to remove a worktree outside the test repository: %s", dir)
			continue
		}
		if err := forceRemoveSubagentWorktree(ctx, workspace, dir); err != nil {
			if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
				t.Errorf("remove test worktree: %v", err)
			}
		}
	}
}

func TestWorkflowTaskWorktreeIsolationSurvivesRestartAndPreservesWork(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		for _, kind := range []string{"clean", "dirty", "committed"} {
			t.Run(backend+"/"+kind, func(t *testing.T) {
				var parents, children atomic.Int32
				var childID, worktree string
				idPattern := regexp.MustCompile(`subagent_id: (task-\d+)`)
				initialChildCalls := map[string]int32{"clean": 2, "dirty": 3, "committed": 4}[kind]
				rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
					if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
						assert.Contains(t, request.Body, "You run in an isolated git worktree copy of the repository")
						assert.NotContains(t, request.Body, "private-worktree-parent")
						n := children.Add(1)
						switch {
						case n == 1:
							return workflowReply{Tool: "ReadFile", Arguments: `{"path":"seed.txt"}`}
						case kind == "clean":
							assert.Contains(t, request.Body, "original-worktree-evidence")
							return workflowReply{Text: "isolated-initial-report"}
						case n == 2:
							return workflowReply{Tool: "WriteFile", Arguments: `{"path":"result.txt","content":"isolated-edit-evidence"}`}
						case kind == "committed" && n == 3:
							return workflowReply{Tool: "Bash", Arguments: `{"command":"git add result.txt && git -c user.name=PW -c user.email=pw-fixture@example.test commit -m task-fixture"}`}
						case n == initialChildCalls:
							return workflowReply{Text: "isolated-initial-report"}
						case n == initialChildCalls+1:
							assert.Contains(t, request.Body, "isolated-initial-report")
							return workflowReply{Tool: "ReadFile", Arguments: `{"path":"result.txt"}`}
						default:
							assert.Contains(t, request.Body, "isolated-edit-evidence")
							return workflowReply{Text: "isolated-resumed-report"}
						}
					}
					switch parents.Add(1) {
					case 1:
						return workflowReply{Tool: "Task", Arguments: `{"description":"Isolated check","prompt":"read and preserve isolated work","subagent_type":"isolated","background":false}`}
					case 2:
						assert.Contains(t, request.Body, "ran in isolated worktree")
						ids := idPattern.FindStringSubmatch(request.Body)
						if !assert.Len(t, ids, 2) {
							return workflowReply{Text: "missing task identity"}
						}
						childID = ids[1]
						return workflowReply{Text: "isolated work acknowledged"}
					case 3:
						return workflowReply{Tool: "Task", Arguments: fmt.Sprintf(`{"task_id":%q,"prompt":"confirm isolated work after restart","background":false}`, childID)}
					default:
						assert.Contains(t, request.Body, "isolated-resumed-report")
						return workflowReply{Text: "restored isolated work acknowledged"}
					}
				}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
					request.AgentsJSON = `{"isolated":{"description":"Isolated file check","prompt":"Keep delegated changes in the isolated worktree.","tools":["ReadFile","WriteFile","Bash"],"isolation":"worktree"}}`
					testhome.InitGit(t, rig.ws)
					require.NoError(t, os.WriteFile(filepath.Join(rig.ws, "seed.txt"), []byte("original-worktree-evidence"), 0600))
					taskFixtureGit(t, rig.ws, "add", "seed.txt")
					taskFixtureGit(t, rig.ws, "-c", "user.name=PW", "-c", "user.email=pw-fixture@example.test", "commit", "-qm", "baseline")
				})
				t.Cleanup(func() { cleanupWorkflowWorktrees(t, ls, rig.ws, worktree) })
				rootHead := gitHead(t.Context(), rig.ws)
				runner := rig.runner(t, ls.id)
				drainTurn(t, runner.RunTurnStreaming(t.Context(), "private-worktree-parent: delegate isolated file work", nil))
				awaitTurnsSettled(t, ls)
				child := ls.agent.Subagent(childID)
				require.NotNil(t, child)
				worktree = subagentWorktreeRoot(child.workspace)
				require.NotEmpty(t, worktree)
				require.NotEqual(t, rig.ws, child.workspace)
				require.NoFileExists(t, filepath.Join(rig.ws, "result.txt"))
				require.Equal(t, rootHead, gitHead(t.Context(), rig.ws))
				if kind == "clean" {
					ls.agent.ClearSubagents(t.Context())
					testwait.Within(t, 5*time.Second, "the clean worktree to be reaped", func() bool {
						_, err := os.Stat(worktree)
						return os.IsNotExist(err)
					})
					require.EqualValues(t, 2, parents.Load())
					require.Equal(t, initialChildCalls, children.Load())
					return
				}
				data, err := os.ReadFile(filepath.Join(child.workspace, "result.txt"))
				require.NoError(t, err)
				require.Equal(t, "isolated-edit-evidence", string(data))
				if kind == "committed" {
					require.Empty(t, taskFixtureGit(t, worktree, "status", "--porcelain", "--untracked-files=all"))
					require.NotEqual(t, rootHead, gitHead(t.Context(), worktree))
				}
				runner.Close()
				ls = restartWorkflowSession(t, rig, ls.id)
				child = ls.agent.Subagent(childID)
				require.NotNil(t, child)
				require.Equal(t, worktree, subagentWorktreeRoot(child.workspace))
				srv := httptest.NewServer(ls.server.handler())
				t.Cleanup(srv.Close)
				status, body := postJSON(t, srv.URL+"/v1/sessions/"+ls.id+"/messages", serverapi.MessageRequest{Text: "Resume the isolated child and verify its saved work"})
				require.Equal(t, http.StatusOK, status, "%s", body)
				testwait.Within(t, 15*time.Second, "the isolated child to finish after restart", func() bool { return parents.Load() >= 4 && !ls.goalBusy() })
				require.EqualValues(t, 4, parents.Load())
				require.Equal(t, initialChildCalls+2, children.Load())
				require.NoFileExists(t, filepath.Join(rig.ws, "result.txt"))
				ls.agent.subagentsMu.Lock()
				retained, tracked := ls.agent.subagentWorktrees[childID]
				ls.agent.subagentsMu.Unlock()
				require.True(t, tracked)
				ls.agent.ClearSubagents(t.Context())
				require.False(t, removeSubagentWorktreeIfClean(t.Context(), rig.ws, retained, nil))
				require.DirExists(t, worktree)
				input, output := ls.agent.UsageTokens()
				require.EqualValues(t, 20*(parents.Load()+children.Load()), input+output)
			})
		}
	}
}

func TestWorkflowTaskUnavailableWorktreeFallsBackToReadOnly(t *testing.T) {
	for _, backend := range []string{"native", "claude"} {
		t.Run(backend, func(t *testing.T) {
			var parents, children atomic.Int32
			rig, ls := workflowRig(t, backend, func(request workflowRequest) workflowReply {
				if strings.Contains(request.Body, "You are a subagent handling one delegated task.") {
					if children.Add(1) == 1 {
						return workflowReply{Tool: "WriteFile", Arguments: `{"path":"must-not-exist.txt","content":"refused"}`}
					}
					assert.Contains(t, request.Body, "read-only")
					return workflowReply{Text: "the shared workspace stayed protected"}
				}
				if parents.Add(1) == 1 {
					return workflowReply{Tool: "Task", Arguments: `{"description":"Unavailable isolation","prompt":"respect the isolation requirement","subagent_type":"isolated","background":false}`}
				}
				assert.Contains(t, request.Body, "worktree isolation unavailable")
				assert.Contains(t, request.Body, "running read-only in the shared workspace")
				return workflowReply{Text: "isolation failure handled explicitly"}
			}, func(rig *clientTestRig, request *serverapi.CreateSessionRequest) {
				request.AgentsJSON = `{"isolated":{"description":"Needs worktree isolation","prompt":"Preserve the isolation boundary.","tools":["WriteFile"],"isolation":"worktree"}}`
				// A temp dir inside some checkout would otherwise isolate the child in that real repository.
				t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(rig.ws))
			})
			runner := rig.runner(t, ls.id)
			drainTurn(t, runner.RunTurnStreaming(t.Context(), "Delegate from a workspace without git history", nil))
			awaitTurnsSettled(t, ls)
			require.NoFileExists(t, filepath.Join(rig.ws, "must-not-exist.txt"))
			require.EqualValues(t, 2, parents.Load())
			require.EqualValues(t, 2, children.Load())
		})
	}
}
