package piko

import (
	"fmt"
	"sync"
	"testing"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/stretchr/testify/require"
)

// Each edit is made in the file and then in the session, and opening the session again takes the file's rules in between.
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
