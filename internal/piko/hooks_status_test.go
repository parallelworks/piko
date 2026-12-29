package piko

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/piko/internal/hooks"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testwait"
	"github.com/stretchr/testify/require"
)

func setHookStatusDelay(t *testing.T, d time.Duration) {
	saved := hookStatusDelay
	hookStatusDelay = d
	t.Cleanup(func() { hookStatusDelay = saved })
}

func TestHookStatusNamesOnlyAHookThatTakesAWhile(t *testing.T) {
	for name, tc := range map[string]struct {
		delay  time.Duration
		script string
		want   []hookStatusMsg
	}{
		"a quick hook, such as one that plays a sound, shows nothing": {
			delay:  time.Hour,
			script: `cat >/dev/null; exit 0`,
		},
		"a slow hook names itself, then clears": {
			delay:  50 * time.Millisecond,
			script: `cat >/dev/null; sleep 0.5; exit 0`,
			want:   []hookStatusMsg{{Text: "Running PermissionRequest hook: "}, {}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			setHookStatusDelay(t, tc.delay)
			env := scriptedEnv(t, permissions.ModeAcceptEdits, tc.script, `{"PermissionRequest":[{"matcher":"Bash","hooks":[{"command":"SCRIPT"}]}]}`)
			var mu sync.Mutex
			var got []hookStatusMsg
			env.agent.SetUISend(func(m any) bool {
				if status, ok := m.(hookStatusMsg); ok {
					mu.Lock()
					got = append(got, status)
					mu.Unlock()
				}
				return true
			})
			args, err := json.Marshal(map[string]string{"command": "ls"})
			require.NoError(t, err)
			_, _, resolved, notices := hooks.ResolvePermissionRequest(t.Context(), env.agent.hooks, "Bash", args, "")
			require.False(t, resolved)
			require.Empty(t, notices)

			mu.Lock()
			defer mu.Unlock()
			require.Len(t, got, len(tc.want))
			for i, want := range tc.want {
				if want.Text == "" {
					require.Empty(t, got[i].Text)
				} else {
					require.Contains(t, got[i].Text, want.Text)
				}
			}
		})
	}
}

func TestHookStatusKeepsNamingASlowHookAnOverlappingDispatchEnds(t *testing.T) {
	setHookStatusDelay(t, 50*time.Millisecond)
	var mu sync.Mutex
	var got []string
	send := func(m any) bool {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, m.(hookStatusMsg).Text)
		return true
	}
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(got) == 0 {
			return "<nothing>"
		}
		return got[len(got)-1]
	}

	var status hookStatus
	endSlow := status.start(send, "slow")
	status.start(send, "quick")()
	testwait.For(t, "the slow hook to be named", func() bool { return last() == "slow" })

	endSubagent := status.start(send, "subagent")
	testwait.For(t, "the overlapping slow hook to be named", func() bool { return last() == "subagent" })
	endSubagent()
	require.Equal(t, "slow", last())

	endSlow()
	require.Empty(t, last())
}
