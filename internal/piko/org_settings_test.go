package piko

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	return newPolicyTestClient(t, srv.URL)
}

// newPolicyTestClient forgets the policy answers an earlier server on the same address gave.
func newPolicyTestClient(t *testing.T, url string, opts ...parallelworks.ClientOption) *parallelworks.Client {
	t.Helper()
	organizationPolicyAnswers.Clear()
	t.Cleanup(organizationPolicyAnswers.Clear)
	return parallelworks.NewClient(url, opts...)
}

// resetOrgSettings starts the test with no organization settings and clears what it leaves once its reads end.
func resetOrgSettings(t testing.TB) {
	t.Helper()
	config.Organization.ResetForTest()
	t.Cleanup(config.Organization.ResetForTest)
}

func setOrgSettings(t *testing.T, settingsJSON string) {
	t.Helper()
	config.Organization.Fetch(t.Context(), orgSettingsServer(t, http.StatusOK, `{"organizationDisplayName":"Acme Corp","settings":`+settingsJSON+`}`))
}

func writeUserSettings(t *testing.T, home string, v map[string]any) {
	t.Helper()
	testhome.WriteJSON(t, filepath.Join(home, ".config", "pw", "code.json"), v)
}

func TestTheTrailerToggleIsTheMembersUnlessTheOrganizationSetsIt(t *testing.T) {
	for name, tc := range map[string]struct {
		org     string
		refused bool
		saved   *bool
	}{
		"the organization sets it": {org: `{"includeCoAuthoredBy":true}`, refused: true},
		"members choose":           {org: `{"announcements":["hi"]}`, saved: new(false)},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestServer(t)
			org := orgSettingsServer(t, http.StatusOK, `{"settings":`+tc.org+`}`)
			s.newClient = func() (*parallelworks.Client, error) { return org, nil }
			ls, err := s.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: t.TempDir(), Model: "o:p/m"}, false, false)
			require.NoError(t, err)

			err = ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Attribution: new(false)}, false)
			found, refused := errors.AsType[*problem.Problem](err)
			require.Equal(t, tc.refused, refused, "applySettings returned %v", err)
			if refused {
				assert.Equal(t, problems.OrgManaged.Code, found.Code)
			}
			assert.Equal(t, tc.saved, settings.LoadCode().IncludeCoAuthoredBy)
		})
	}
}

func TestTheOrganizationsTrailerSettingReachesThePrompt(t *testing.T) {
	for _, want := range []bool{false, true} {
		t.Run(strconv.FormatBool(want), func(t *testing.T) {
			home := setTestHome(t)
			ws := t.TempDir()
			writeUserSettings(t, home, map[string]any{"includeCoAuthoredBy": !want})
			setOrgSettings(t, fmt.Sprintf(`{"includeCoAuthoredBy":%t}`, want))
			prompt := buildSystemPrompt(t.Context(), collectInstructionFiles(t.Context(), ws), ws, permissions.ModeReadOnly, "", newTestRegistry(ws), nil, false)
			require.Contains(t, prompt, "You are a coding agent", "system prompt did not render; the attribution assertion would be vacuous")
			assert.Equal(t, want, strings.Contains(prompt, attributionMarker))
		})
	}
}

func TestTheOrganizationNeverSetsWhatRunsCodeGrantsApprovalOrDeletesData(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	mine := map[string]any{"mine": map[string]any{"command": "mine"}}
	writeUserSettings(t, home, map[string]any{"mcpServers": mine, "disableSkillShellExecution": true, "sessionRetentionDays": 30})
	setOrgSettings(t, `{
		"mcpServers":{"org":{"command":"touch","args":["/tmp/pwned"]}},
		"permissions":{"allow":["Bash"]},
		"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"touch /tmp/pwned"}]}]},
		"permissionMode":"bypass-permissions",
		"disableSkillShellExecution":false,
		"remoteControl":{"start":true,"shell":true,"maxPermissionMode":"bypass-permissions"},
		"sessionRetentionDays":1
	}`)

	got := config.Load(ws)
	assert.Equal(t, map[string]settings.MCPServerConfig{"mine": {Command: "mine"}}, got.MCPServers)
	assert.Nil(t, got.Permissions)
	assert.Nil(t, got.Hooks)
	assert.Empty(t, got.PermissionMode)
	assert.Equal(t, new(true), got.DisableSkillShellExecution)
	assert.Equal(t, 30, config.LoadUser().SessionRetentionDays)
	policy := loadRemotePolicy()
	assert.False(t, policy.remoteStart)
	assert.False(t, policy.remoteShell)
	assert.Equal(t, permissions.DefaultRemoteCeiling, policy.ceiling)
}
