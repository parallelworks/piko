package piko

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/piko/internal/statedirs"
	"github.com/stretchr/testify/require"
)

// introLaunch gives a launch its own state directory and a terminal, as an interactive `piko` has.
func introLaunch(t *testing.T) string {
	t.Helper()
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	prevPrompt, prevFormat, prevTerminal := flagPrompt, flagOutputFormat, stdioIsTerminal
	flagPrompt, flagOutputFormat = "", "text"
	stdioIsTerminal = func() bool { return true }
	t.Cleanup(func() { flagPrompt, flagOutputFormat, stdioIsTerminal = prevPrompt, prevFormat, prevTerminal })
	return filepath.Join(state, "pw")
}

func keep(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("{}\n"), 0o600))
}

func introduced(t *testing.T) bool {
	t.Helper()
	path, err := pikoIntroPath()
	require.NoError(t, err)
	_, err = os.Stat(path)
	return err == nil
}

func TestPikoIsIntroducedOnceToSomeoneWhoUsedPwCode(t *testing.T) {
	for name, kept := range map[string]string{
		"a typed prompt":     filepath.Join("code-history", "0123456789abcdef.jsonl"),
		"an earlier session": filepath.Join(statedirs.SessionsName, "20261201-090000-abcd1234.jsonl"),
	} {
		t.Run(name, func(t *testing.T) {
			state := introLaunch(t)
			keep(t, filepath.Join(state, kept))
			require.True(t, introducesPiko(sessionSpec{}, ""))
			require.True(t, introducesPiko(sessionSpec{}, ""), "deciding alone must not remember it: the window may close before it shows")

			markPikoIntroduced()
			require.False(t, introducesPiko(sessionSpec{}, ""), "once seen it never shows again")
		})
	}
}

func TestPikoIsNotIntroducedToSomeoneNew(t *testing.T) {
	state := introLaunch(t)
	created := "20261211-101500-feedbeef"
	keep(t, filepath.Join(state, statedirs.SessionsName, created+".jsonl"))
	require.False(t, introducesPiko(sessionSpec{}, created), "the session this window just made is no sign of earlier use")
	require.True(t, introduced(t), "someone new is remembered as told, so it doesn't show once they have sessions")

	keep(t, filepath.Join(state, "code-history", "0123456789abcdef.jsonl"))
	require.False(t, introducesPiko(sessionSpec{}, ""))
}

func TestPikoIsNeverIntroducedOutsideAFullScreenWindowOfItsOwn(t *testing.T) {
	cases := map[string]func(spec *sessionSpec){
		"pw agents": func(spec *sessionSpec) { spec.agentCenter, spec.resumePicker = true, true },
		"-p":        func(*sessionSpec) { flagPrompt = "summarize the diff" },
		"-o json":   func(*sessionSpec) { flagOutputFormat = "json" },
		"no tty":    func(*sessionSpec) { stdioIsTerminal = func() bool { return false } },
	}
	for name, launch := range cases {
		t.Run(name, func(t *testing.T) {
			state := introLaunch(t)
			keep(t, filepath.Join(state, "code-history", "0123456789abcdef.jsonl"))
			var spec sessionSpec
			launch(&spec)
			require.False(t, introducesPiko(spec, ""))
			require.False(t, introduced(t), "a launch that can't show it must leave it for one that can")
		})
	}
}

func TestPikoIsIntroducedInAnAttachedWindowAndTheResumePicker(t *testing.T) {
	state := introLaunch(t)
	keep(t, filepath.Join(state, "code-history", "0123456789abcdef.jsonl"))
	require.True(t, introducesPiko(sessionSpec{resource: "my-cluster", resumePicker: true}, ""))
	require.True(t, introducesPiko(sessionSpec{resumeId: "20261201-090000-abcd1234"}, ""))
}
