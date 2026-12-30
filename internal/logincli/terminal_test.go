package logincli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// startedProcess is a sign-in that runs, for a test of how it was started.
type startedProcess struct{ process }

func TestACommandRefusedItsTerminalIsStartedAgain(t *testing.T) {
	refused, other := &fs.PathError{Op: "fork/exec", Path: "claude", Err: syscall.EPERM}, errors.New("another error")
	for name, tc := range map[string]struct {
		// tries are the errors of each try, the last of which goes for any after it.
		tries []error
		// buildErr is build's own error, and canceled ends the sign-in during the first try.
		buildErr error
		canceled bool
		want     error
		starts   int
	}{
		"it starts at once":                  {tries: []error{nil}, starts: 1},
		"refused once":                       {tries: []error{refused, nil}, starts: 2},
		"refused twice":                      {tries: []error{refused, refused, nil}, starts: 3},
		"refused every time":                 {tries: []error{refused}, want: refused, starts: 3},
		"another error":                      {tries: []error{other, nil}, want: other, starts: 1},
		"another error after it was refused": {tries: []error{refused, other, nil}, want: other, starts: 2},
		"canceled as it was refused":         {tries: []error{refused, nil}, canceled: true, want: refused, starts: 1},
		"the command can't be built":         {buildErr: refused, want: refused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var built, given []*exec.Cmd
			terminal, err := startCommand(ctx, func(ctx context.Context) (*exec.Cmd, error) {
				if tc.buildErr != nil {
					return nil, tc.buildErr
				}
				built = append(built, exec.CommandContext(ctx, "claude"))
				return built[len(built)-1], nil
			}, func(cmd *exec.Cmd) (process, error) {
				given = append(given, cmd)
				if tc.canceled {
					cancel()
				}
				if err := tc.tries[min(len(given), len(tc.tries))-1]; err != nil {
					return nil, err
				}
				return startedProcess{}, nil
			})
			require.Equal(t, tc.want, err)
			require.Equal(t, tc.want == nil, terminal != nil)
			require.Len(t, given, tc.starts)
			require.Equal(t, built, given)
			for i := range given {
				require.NotContains(t, given[:i], given[i], "a command was started twice")
			}
		})
	}
}

// conpty names the entry it can't pass on, value and all.
func TestAnEnvironmentThatCannotBePassedOnStaysOutOfTheError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	build := func(ctx context.Context) (*exec.Cmd, error) {
		cmd := exec.CommandContext(ctx, "claude")
		cmd.Env = []string{"TOKEN=secret\x00"}
		return cmd, nil
	}
	_, err := startCommand(t.Context(), build, func(cmd *exec.Cmd) (process, error) {
		if i := slices.IndexFunc(cmd.Env, func(entry string) bool { return strings.Contains(entry, "\x00") }); i >= 0 {
			return nil, fmt.Errorf("environment entry %q: %w", cmd.Env[i], syscall.EINVAL)
		}
		return startedProcess{}, nil
	})
	require.ErrorContains(t, err, "NUL")
	require.NotContains(t, err.Error(), "secret")
}
