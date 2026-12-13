package code

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Before a session exists, its start screen lists the machine's folders to choose where it starts.
func TestDirectoriesListsTheFoldersASessionCanStartIn(t *testing.T) {
	_, srv := newTestServer(t)
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	root := filepath.Join(home, "dev")
	for _, dir := range []string{"core/.git", "docs", ".cache", "private/keys"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, dir), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "notes.txt"), nil, 0o644))
	require.NoError(t, os.Symlink(filepath.Join(root, "docs"), filepath.Join(root, "linked")))
	require.NoError(t, os.Symlink(filepath.Join(root, "notes.txt"), filepath.Join(root, "linked-file")))
	require.NoError(t, os.Symlink(filepath.Join(root, "gone"), filepath.Join(root, "dangling")))

	list := func(path, filter string, header http.Header) (int, serverapi.Directories) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/directories?"+url.Values{"path": {path}, "filter": {filter}}.Encode(), nil)
		require.NoError(t, err)
		req.Header = header
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		var out serverapi.Directories
		if resp.StatusCode == http.StatusOK {
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
		}
		return resp.StatusCode, out
	}
	folder := func(name string) serverapi.Directory { return serverapi.Directory{Name: name} }

	status, listed := list(root, "", http.Header{})
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, root, listed.Path)
	assert.Equal(t, home, listed.Home)
	assert.Equal(t, []serverapi.Directory{folder(".cache"), {Name: "core", Repository: true}, folder("docs"), folder("linked"), folder("private")}, listed.Entries,
		"files and links that lead to no folder are left out, and a link to a folder is one")
	assert.False(t, listed.Truncated)

	_, fromHome := list("~/dev", "", http.Header{})
	assert.Equal(t, root, fromHome.Path)
	_, atHome := list("", "", http.Header{})
	assert.Equal(t, home, atHome.Path)
	assert.Contains(t, atHome.Entries, folder("dev"))

	_, filtered := list(root, "C", http.Header{})
	assert.Equal(t, []serverapi.Directory{{Name: "core", Repository: true}, folder(".cache"), folder("docs")}, filtered.Entries, "names starting with the filter come first")

	require.NoError(t, settings.UpdateCodeRules("deny", func(rules []string) []string { return append(rules, "ReadFile(~/dev/private/**)") }))
	_, guarded := list(root, "", http.Header{})
	assert.NotContains(t, guarded.Entries, folder("private"), "a folder a deny rule covers is not named")
	status, _ = list(filepath.Join(root, "private"), "", http.Header{})
	assert.Equal(t, http.StatusUnprocessableEntity, status)

	remote := http.Header{"X-Pw-User": {"alice"}}
	status, _ = list(root, "", remote)
	assert.Equal(t, http.StatusForbidden, status, "a machine that refuses remote starts lists nothing to start in")
	require.NoError(t, settings.SaveCodeRemoteStart(true))
	status, _ = list(root, "", remote)
	assert.Equal(t, http.StatusOK, status)

	for _, bad := range []string{"dev", "~other/dev", filepath.Join(root, "gone"), filepath.Join(root, "notes.txt")} {
		status, _ = list(bad, "", http.Header{})
		assert.Equal(t, http.StatusUnprocessableEntity, status, bad)
	}
}

func TestDirectoriesStopAtTheMostOneAnswerLists(t *testing.T) {
	setTestHome(t)
	root := t.TempDir()
	for i := range serverapi.MaxDirectories + 2 {
		require.NoError(t, os.Mkdir(filepath.Join(root, "run-"+string(rune('a'+i%26))+"-"+string(rune('a'+i/26%26))+string(rune('a'+i/676))), 0o755))
	}
	require.NoError(t, os.Mkdir(filepath.Join(root, "zz-results"), 0o755))

	listed, err := listDirectories(root, "")
	require.NoError(t, err)
	assert.Len(t, listed.Entries, serverapi.MaxDirectories)
	assert.True(t, listed.Truncated)
	assert.NotContains(t, listed.Entries, serverapi.Directory{Name: "zz-results"})

	found, err := listDirectories(root, "results")
	require.NoError(t, err)
	assert.Equal(t, []serverapi.Directory{{Name: "zz-results"}}, found.Entries, "a filter reaches a folder past the cap")
	assert.False(t, found.Truncated)
}
