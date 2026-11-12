package code

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/settings"
	"github.com/parallelworks/core/internal/testwait"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDelegatedUsageLimitSubprocess(t *testing.T) {
	if os.Getenv("PW_DELEGATED_USAGE_HELPER") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg != "--system-prompt-file" || i+1 >= len(os.Args) {
			continue
		}
		prompt, err := os.ReadFile(os.Args[i+1])
		require.NoError(t, err)
		if strings.Contains(string(prompt), "You are a subagent handling one delegated task.") {
			t.Setenv("PW_CLAUDE_SHARED_CALLS", "")
			if filepath.Base(os.Getenv("CLAUDE_CONFIG_DIR")) == "work" {
				t.Setenv("PW_CLAUDE_STREAM_EVENTS", fmt.Sprintf(`[{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d}}]`, time.Now().Add(3*time.Hour).Unix()))
				t.Setenv("PW_CLAUDE_CONTEXT_ERROR", "You've hit your limit")
			}
		}
		break
	}
	TestClaudeAgentSubprocess(t)
}

func TestDelegatedClaudeAccountSwitchSerializesPendingSelections(t *testing.T) {
	setTestHome(t)
	root := NewAgent(AgentConfig{Workspace: t.TempDir(), Model: "o:p/model", ClaudeAccount: "work"})
	t.Cleanup(func() { root.Close(t.Context()) })
	_, finish := root.beginTurn()
	defer finish()
	children := make([]*Agent, 2)
	root.subagents = map[string]*Agent{}
	for i := range children {
		id := fmt.Sprintf("task-%d", i)
		children[i] = root.newChildAgent(root, childSpec{taskId: id, model: root.Model(), workspace: root.workspace, mode: permissions.ModeReadOnly})
		root.subagents[id] = children[i]
	}
	require.True(t, root.holdForTurn(serverapi.SessionSettingsPatch{ClaudeAccount: new("first"), Model: new("o:p/later")}))
	root.modelMetadataMu.Lock()
	unblock := sync.OnceFunc(root.modelMetadataMu.Unlock)
	var workers sync.WaitGroup
	defer func() {
		unblock()
		workers.Wait()
	}()
	workers.Go(children[0].applyHeldClaudeAccount)
	testwait.Within(t, 10*time.Second, "the first child to extract the queued account", func() bool { return root.heldSettings().ClaudeAccount == nil })
	if root.claudeAccountSwitchMu.TryLock() {
		root.claudeAccountSwitchMu.Unlock()
		t.Fatal("the first selection was not serialized through application")
	}
	require.True(t, root.holdForTurn(serverapi.SessionSettingsPatch{ClaudeAccount: new("second")}))
	workers.Go(children[1].applyHeldClaudeAccount)
	unblock()
	workers.Wait()
	require.Equal(t, "second", root.ClaudeAccount())
	require.Equal(t, "o:p/model", root.Model())
	require.Nil(t, root.heldSettings().ClaudeAccount)
	require.Equal(t, "o:p/later", *root.heldSettings().Model)
	for _, child := range children {
		require.Equal(t, "second", child.ownClaudeAccount())
	}
}

func TestClaudeAccountHandoffSerializesWithRootTurnCompletion(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		for _, blockedChild := range []bool{false, true} {
			t.Run(fmt.Sprintf("hosted=%t/blocked-child=%t", hosted, blockedChild), func(t *testing.T) {
				ls := newSettingsTestSession(t)
				root := ls.agent
				root.setClaudeAccount("work")
				finish := ls.finishTurn
				if hosted {
					startTestTurn(ls)
				} else {
					root.turnHold = nil
					_, finish = root.beginTurn()
				}
				finish = sync.OnceFunc(finish)
				defer finish()
				first := serverapi.SessionSettingsPatch{
					ClaudeAccount: new("first"), PersistClaudeAccount: true,
					Model: new("o:p/next"), PersistModel: true,
					Effort: new("low"), PersistEffort: true,
					Allocation: new("research"), PersistAllocation: true,
				}
				require.True(t, root.changeTurnSettings(first))
				var workers sync.WaitGroup
				unblock := func() {}
				defer func() {
					unblock()
					workers.Wait()
				}()
				if blockedChild {
					child := root.newChildAgent(root, childSpec{taskId: "background-task", model: root.Model(), workspace: root.workspace, mode: permissions.ModeReadOnly})
					root.subagents = map[string]*Agent{"background-task": child}
					root.modelMetadataMu.Lock()
					unblock = sync.OnceFunc(root.modelMetadataMu.Unlock)
					workers.Go(child.applyHeldClaudeAccount)
					testwait.Within(t, 10*time.Second, "the background child to extract the old selection", func() bool { return root.heldTurnSettings().ClaudeAccount == nil })
					require.Equal(t, "work", root.ClaudeAccount())
					require.Equal(t, "o:p/m", root.Model())
				}
				require.True(t, root.changeTurnSettings(serverapi.SessionSettingsPatch{ClaudeAccount: new("second"), PersistClaudeAccount: true, Effort: new("high"), PersistEffort: true}))
				apply := applyHeldSettings
				var applications atomic.Int32
				applyHeldSettings = func(a *Agent, p serverapi.SessionSettingsPatch) {
					if a == root {
						applications.Add(1)
						if a.claudeAccountSwitchMu.TryLock() {
							a.claudeAccountSwitchMu.Unlock()
							t.Error("ordinary turn completion did not serialize account application")
						}
						if blockedChild {
							assert.Equal(t, "first", a.ClaudeAccount(), "ordinary completion overtook the background handoff")
						}
					}
					apply(a, p)
				}
				t.Cleanup(func() { applyHeldSettings = apply })
				finishing := make(chan struct{})
				workers.Go(func() {
					close(finishing)
					finish()
				})
				<-finishing
				unblock()
				workers.Wait()
				require.EqualValues(t, 1, applications.Load())
				require.Equal(t, "second", root.ClaudeAccount())
				require.Equal(t, "o:p/next", root.Model())
				require.Equal(t, "high", root.Effort())
				require.Equal(t, "research", root.Allocation())
				require.Equal(t, serverapi.SessionSettingsPatch{}, root.heldTurnSettings())
				if hosted {
					ls.mu.Lock()
					active := ls.turnActive
					ls.mu.Unlock()
					require.False(t, active)
				} else {
					require.False(t, root.turnActive())
				}
				prefs := settings.LoadCode()
				require.Equal(t, "second", prefs.ClaudeAccount)
				require.Equal(t, "o:p/next", prefs.Model)
				require.Equal(t, "high", prefs.Effort)
				require.Equal(t, "research", prefs.Allocation)
				header, _, _, err := LoadSession(root.sessionId)
				require.NoError(t, err)
				require.Equal(t, "second", header.ClaudeAccount)
				require.Equal(t, "o:p/next", header.Model)
				require.Equal(t, "high", header.Effort)
				require.Equal(t, "research", header.Allocation)
			})
		}
	}
}

func TestDelegatedClaudeUsageLimitUsesTheRootsQueuedAccount(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		for _, children := range []int{1, 2} {
			t.Run(fmt.Sprintf("hosted=%t/children=%d", hosted, children), func(t *testing.T) {
				rig := newClientTestRig(t)
				installClaudeTestBinary(t)
				executable, err := os.Executable()
				require.NoError(t, err)
				bin := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexec '"+strings.ReplaceAll(executable, "'", "'\\''")+"' -test.run=TestDelegatedUsageLimitSubprocess -- \"$@\"\n"), 0700))
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				t.Setenv("PW_DELEGATED_USAGE_HELPER", "1")
				for _, account := range []string{"work", "personal"} {
					_, err := claudecode.AccountConfig(account, true)
					require.NoError(t, err)
				}
				ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/sonnet", ClaudeAccount: "work", PermissionMode: "bypass-permissions"}, false, false)
				require.NoError(t, err)
				a := ls.agent
				suppressAutoName(a)
				finish := ls.finishTurn
				if hosted {
					startTestTurn(ls)
				} else {
					a.turnHold = nil
					_, finish = a.beginTurn()
				}
				finish = sync.OnceFunc(finish)
				defer finish()
				model, effort, allocation := a.Model(), a.Effort(), a.Allocation()
				calls := make([]map[string]any, children)
				for i := range calls {
					calls[i] = map[string]any{"name": "Task", "input": map[string]any{"description": fmt.Sprintf("Limited child %d", i), "prompt": fmt.Sprintf("delegated-limit-marker-%d", i), "background": false}}
				}
				encoded, err := json.Marshal(calls)
				require.NoError(t, err)
				t.Setenv("PW_CLAUDE_SHARED_CALLS", string(encoded))
				t.Setenv("PW_CLAUDE_SHARED_ONCE", filepath.Join(t.TempDir(), "root-task-once"))
				profiles := filepath.Join(t.TempDir(), "profiles.jsonl")
				t.Setenv("PW_CLAUDE_PROFILE_LOG", profiles)
				previousWait := waitForUsageLimit
				t.Cleanup(func() { waitForUsageLimit = previousWait })
				var waiting atomic.Int32
				selected := make(chan struct{})
				releaseWait := sync.OnceFunc(func() { close(selected) })
				waitForUsageLimit = func(ctx context.Context, _ time.Time, keepWaiting func() bool) error {
					waiting.Add(1)
					select {
					case <-selected:
						assert.False(t, keepWaiting(), "a child's wait did not apply the root's selected replacement")
						assert.Equal(t, model, a.Model())
						assert.Equal(t, effort, a.Effort())
						assert.Equal(t, allocation, a.Allocation())
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				var turnErr error
				go func() {
					_, turnErr = a.RunTurn(ctx, "delegate work and finish the task")
					close(done)
				}()
				defer func() {
					cancel()
					releaseWait()
					<-done
				}()
				testwait.Within(t, 10*time.Second, "the foreground children to wait for their usage limit", func() bool { return waiting.Load() == int32(children) })
				_, err = handleClaudeCode(t.Context(), a, "use personal")
				require.NoError(t, err)
				require.Contains(t, announced(a), "Claude Code account: personal (applies after this turn)")
				require.Equal(t, "work", a.ClaudeAccount(), "selecting an account changed a live request")
				require.True(t, a.changeTurnSettings(serverapi.SessionSettingsPatch{Model: new("claude-code/opus"), Effort: new("low"), Allocation: new("next-allocation")}))
				releaseWait()
				testwait.Within(t, 10*time.Second, "the delegated work to resume on the replacement account", func() bool {
					select {
					case <-done:
						return true
					default:
						return false
					}
				})
				require.NoError(t, turnErr)
				require.Equal(t, "personal", a.ClaudeAccount())
				require.Equal(t, model, a.Model())
				require.Equal(t, effort, a.Effort())
				require.Equal(t, allocation, a.Allocation())
				require.Len(t, a.liveSubagents(), children)
				for _, child := range a.liveSubagents() {
					require.Equal(t, "personal", child.ownClaudeAccount())
				}
				data, err := os.ReadFile(profiles)
				require.NoError(t, err)
				used := map[string]int{}
				var first string
				for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
					var entry struct {
						Profile string   `json:"profile"`
						Args    []string `json:"args"`
					}
					require.NoError(t, json.Unmarshal([]byte(line), &entry))
					if !slices.Contains(entry.Args, "--replay-user-messages") {
						continue
					}
					account := filepath.Base(entry.Profile)
					used[account]++
					if first == "" {
						first = account
					}
					require.Equal(t, "sonnet", entry.Args[slices.Index(entry.Args, "--model")+1], "a pending model applied mid-turn")
				}
				require.Equal(t, "work", first)
				require.Equal(t, map[string]int{"work": children + 1, "personal": children + 1}, used, "the parent did not restart on the selected account after the Task boundary")
				held := a.heldTurnSettings()
				require.Nil(t, held.ClaudeAccount)
				require.Equal(t, "claude-code/opus", *held.Model)
				require.Equal(t, "low", *held.Effort)
				require.Equal(t, "next-allocation", *held.Allocation)
				finish()
				require.Equal(t, "personal", a.ClaudeAccount())
				require.Equal(t, "claude-code/opus", a.Model())
				require.Equal(t, "low", a.Effort())
				require.Equal(t, "next-allocation", a.Allocation())
			})
		}
	}
}
