package config

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
)

func orgSettingsServer(t *testing.T, status int, body string) *parallelworks.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/code/settings" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return parallelworks.NewClient(srv.URL)
}

func setOrgSettings(t *testing.T, settingsJSON string) {
	t.Helper()
	Organization.Fetch(t.Context(), orgSettingsServer(t, http.StatusOK, `{"organizationDisplayName":"Acme Corp","settings":`+settingsJSON+`}`))
}

func writeUserSettings(t *testing.T, home string, v map[string]any) {
	t.Helper()
	writeJSON(t, filepath.Join(home, ".config", "pw", "code.json"), v)
}

func TestOrganizationSettingsWinOverEverySettingsFile(t *testing.T) {
	home := isolatedHome(t)
	ws := t.TempDir()
	writeUserSettings(t, home, map[string]any{"model": "o:p/mine", "effort": "high", "includeCoAuthoredBy": true})
	writeJSON(t, settings.ProjectSettingsPath(ws, "settings.json"), map[string]any{"model": "o:p/project"})
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	setOrgSettings(t, `{"model":"o:p/org","includeCoAuthoredBy":false}`)

	got := Load(ws)
	assert.Equal(t, "o:p/org", got.Model)
	assert.Equal(t, new(false), got.IncludeCoAuthoredBy)
	assert.Equal(t, "high", got.Effort, "a key the organization leaves out keeps the member's own")
}

func TestOrganizationSettingsReplaceTheMembersValuesWhole(t *testing.T) {
	home := isolatedHome(t)
	writeUserSettings(t, home, map[string]any{"maxTurns": 30, "agentsKeymap": map[string]any{"up": []string{"k"}, "down": []string{"j"}}})
	setOrgSettings(t, `{"maxTurns":0,"agentsKeymap":{"up":["w"]}}`)

	got := LoadUser()
	assert.Zero(t, got.MaxTurns, "a zero the organization sets replaces the member's value")
	assert.Equal(t, map[string][]string{"up": {"w"}}, got.AgentsKeymap, "the organization's map replaces the member's whole, not key by key")
}

func TestMembersKeepTheirOwnSettingsWhenTheOrganizationCannotBeRead(t *testing.T) {
	home := isolatedHome(t)
	writeUserSettings(t, home, map[string]any{"includeCoAuthoredBy": false})
	Organization.Fetch(t.Context(), orgSettingsServer(t, http.StatusServiceUnavailable, `{"error":"unavailable"}`))
	assert.Equal(t, new(false), LoadUser().IncludeCoAuthoredBy)
}
