package piko

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/parallelworks/piko/settings"
	"github.com/stretchr/testify/require"
)

func denyInProject(rule string) permissions.Rule {
	return permissions.Rule{Raw: rule, Source: permissions.SourceProject, Kind: permissions.KindDeny}
}

// awaitStopped waits until n calls of the agent's method are stopped at a lock.
func awaitStopped(t *testing.T, method string, n int) {
	t.Helper()
	testwait.For(t, fmt.Sprintf("%d of %s to stop at a lock", n, method), func() bool {
		stacks := make([]byte, 4<<20)
		stopped := 0
		for stack := range strings.SplitSeq(string(stacks[:runtime.Stack(stacks, true)]), "\n\n") {
			if strings.Contains(stack, "[sync.Mutex.Lock") && strings.Contains(stack, "(*Agent)."+method+"(") {
				stopped++
			}
		}
		return stopped == n
	})
}

// An edit is in the file before it is in the session, so another one in between would end in a different order in each.
func TestARuleEditWaitsForTheOneBeforeItToReachTheSession(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Model: "m"})
	var editing sync.WaitGroup
	add := func(rule string) {
		editing.Go(func() {
			if err := a.AddPermissionRule(t.Context(), permissions.KindDeny, rule, permissions.SourceProject); err != nil {
				t.Error(err)
			}
		})
	}
	first, second := denyInProject("ReadFile(first.txt)"), denyInProject("ReadFile(second.txt)")
	a.rulesMu.Lock()
	unlock := sync.OnceFunc(a.rulesMu.Unlock)
	defer unlock()
	add(first.Raw)
	awaitStopped(t, "AddPermissionRule", 1)
	require.Equal(t, []permissions.Rule{first}, config.Now(ws).PermissionRules())
	require.Empty(t, a.PermissionRules())
	add(second.Raw)
	awaitStopped(t, "AddPermissionRule", 2)
	require.Equal(t, []permissions.Rule{first}, config.Now(ws).PermissionRules())
	unlock()
	editing.Wait()
	require.Equal(t, []permissions.Rule{first, second}, config.Now(ws).PermissionRules())
	require.Equal(t, []permissions.Rule{first, second}, a.PermissionRules())
}

// What a session opened again takes from the files must not be from before an edit it had to wait for.
func TestReloadedRulesHoldAnEditMadeWhileTheReloadWaited(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Model: "m"})
	var reloading sync.WaitGroup
	a.rulesMu.Lock()
	unlock := sync.OnceFunc(a.rulesMu.Unlock)
	defer unlock()
	reloading.Go(a.ReloadPermissionRules)
	awaitStopped(t, "ReloadPermissionRules", 1)
	edited := denyInProject("ReadFile(secret.txt)")
	require.NoError(t, settings.SaveWorkspaceRules(t.Context(), ws, "settings.json", "deny", func([]string) []string { return []string{edited.Raw} }))
	a.engine.SetRules([]permissions.Rule{edited})
	unlock()
	reloading.Wait()
	require.Equal(t, []permissions.Rule{edited}, a.PermissionRules())
}

func TestHooksHearOnceOfARuleTheSessionDidNotHave(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hook needs bash")
	}
	setTestHome(t)
	a := NewAgent(AgentConfig{Workspace: t.TempDir(), Mode: permissions.ModeBypass, Model: "m"})
	heard := filepath.Join(t.TempDir(), "heard")
	attachUserHooks(t, a, map[hooks.Event]string{hooks.ConfigChange: "echo changed >> " + heard})
	for range 2 {
		require.NoError(t, a.AddPermissionRule(t.Context(), permissions.KindDeny, "ReadFile(secret.txt)", permissions.SourceProject))
	}
	a.hooks.Shutdown(30 * time.Second)
	got, err := os.ReadFile(heard)
	require.NoError(t, err)
	require.Equal(t, "changed\n", string(got))
}

func TestRulesEditedAtOnceAreTheSameInTheSessionAndItsFile(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	a := NewAgent(AgentConfig{Workspace: ws, Mode: permissions.ModeBypass, Model: "m"})
	rule := func(round, i int) string { return fmt.Sprintf("ReadFile(%d-%d.txt)", round, i) }
	for round := range 10 {
		var editing sync.WaitGroup
		for i := range 8 {
			editing.Go(func() {
				if err := a.AddPermissionRule(t.Context(), permissions.KindDeny, rule(round, i), permissions.SourceProject); err != nil {
					t.Error(err)
				}
			})
			editing.Go(a.ReloadPermissionRules)
			if round > 0 && i%2 == 0 {
				editing.Go(func() {
					if _, err := a.RemovePermissionRule(t.Context(), permissions.KindDeny, rule(round-1, i)); err != nil {
						t.Error(err)
					}
				})
			}
		}
		editing.Wait()
		require.Len(t, a.PermissionRules(), 8+4*round)
		require.Equal(t, config.Now(ws).PermissionRules(), a.PermissionRules())
	}
}
