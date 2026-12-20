package inputhistory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/parallelworks/piko/appdirs"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

func setTestState(t *testing.T) string {
	t.Helper()
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	return state
}

func writeHistoryFixture(t *testing.T, workspace, lines string) string {
	t.Helper()
	path, err := historyFilePath(workspace)
	require.NoError(t, err)
	require.NoError(t, appdirs.EnsureParent(path))
	require.NoError(t, os.WriteFile(path, []byte(lines), 0o600))
	return path
}

func TestInputHistoryPerWorkspaceIsolation(t *testing.T) {
	setTestState(t)
	require.Nil(t, Load("/ws/a"))
	writeHistoryFixture(t, "/ws/a", "\"alpha\"\n")
	writeHistoryFixture(t, "/ws/b", "\"beta\"\n")
	require.Equal(t, []tui.InputEntry{{Text: "alpha"}}, Load("/ws/a"))
	require.Equal(t, []tui.InputEntry{{Text: "beta"}}, Load("/ws/b"))
}

func TestInputHistoryCompactionThreshold(t *testing.T) {
	for _, tc := range []struct {
		name               string
		entries, wantLines int
	}{
		{"at threshold", 1000, 1000},
		{"over threshold", 1001, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestState(t)
			const ws = "/capped"
			var lines strings.Builder
			for i := range tc.entries {
				fmt.Fprintf(&lines, "\"p%d\"\n", i)
			}
			path := writeHistoryFixture(t, ws, lines.String())

			got := Load(ws)
			require.Len(t, got, 500)
			require.Equal(t, fmt.Sprintf("p%d", tc.entries-500), got[0].Text)
			require.Equal(t, fmt.Sprintf("p%d", tc.entries-1), got[len(got)-1].Text)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, tc.wantLines, strings.Count(string(data), "\n"))
			require.Equal(t, got, Load(ws))
		})
	}
}

func TestInputHistoryReadsLegacyAndPasteEntries(t *testing.T) {
	setTestState(t)
	const ws = "/pastes"
	writeHistoryFixture(t, ws, `"plain\nmultiline"
{"text":"[Pasted text #1 +2 lines] fix","pastes":[{"placeholder":"[Pasted text #1 +2 lines]","id":1,"session":"s1"}]}
`)
	require.Equal(t, []tui.InputEntry{
		{Text: "plain\nmultiline"},
		{Text: "[Pasted text #1 +2 lines] fix", Pastes: []serverapi.PasteRef{{Placeholder: "[Pasted text #1 +2 lines]", Id: 1, Session: "s1"}}},
	}, Load(ws))
}

func TestInputHistoryAppendDelegatesRecord(t *testing.T) {
	state := setTestState(t)
	wantPath := filepath.Join(state, "pw", "code-history", "7e7588ea7bf26b55.jsonl")
	appendErr := errors.New("append failed")
	for _, tc := range []struct {
		name  string
		entry tui.InputEntry
		want  string
	}{
		{"plain", tui.InputEntry{Text: "plain\nmultiline"}, `"plain\nmultiline"`},
		{"paste", tui.InputEntry{Text: "paste", Pastes: []serverapi.PasteRef{{Placeholder: "paste", Id: 1, Session: "s1"}}}, `{"text":"paste","pastes":[{"placeholder":"paste","id":1,"session":"s1"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Append("/pastes", tc.entry, func(path string, records ...any) error {
				require.Equal(t, wantPath, path)
				require.DirExists(t, filepath.Dir(path))
				require.Len(t, records, 1)
				data, err := json.Marshal(records[0])
				require.NoError(t, err)
				require.JSONEq(t, tc.want, string(data))
				return appendErr
			})
			require.ErrorIs(t, err, appendErr)
		})
	}
}
