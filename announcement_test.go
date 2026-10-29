package code

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/cmd/cli/settings"
	parallelworks "github.com/parallelworks/sdk/go/v7"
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

func announcementAtLaunch(t *testing.T, sdk *parallelworks.Client, own ...string) tui.AnnouncementMsg {
	t.Helper()
	orgName, org := fetchOrgSettings(t.Context(), sdk)
	return launchAnnouncement(settings.CodeSettings{Announcements: own}, orgName, org)
}

func TestTheOrganizationsAnnouncementsReplaceTheUsersOwn(t *testing.T) {
	sdk := orgSettingsServer(t, http.StatusOK, `{"organizationDisplayName":"Acme Corp","settings":{"announcements":["New models are available."]}}`)
	assert.Equal(t, tui.AnnouncementMsg{From: "Acme Corp", Text: "New models are available."}, announcementAtLaunch(t, sdk, "Mine"))
}

func TestOwnAnnouncementsShowUncreditedWhenTheOrganizationSetsNone(t *testing.T) {
	sdk := orgSettingsServer(t, http.StatusOK, `{"organizationDisplayName":"Acme Corp","settings":{}}`)
	assert.Equal(t, tui.AnnouncementMsg{Text: "Mine"}, announcementAtLaunch(t, sdk, "Mine"))
}

func TestOwnAnnouncementsShowWhenTheOrganizationCannotBeRead(t *testing.T) {
	sdk := orgSettingsServer(t, http.StatusNotFound, `{"error":"Not Found"}`)
	assert.Equal(t, tui.AnnouncementMsg{Text: "Mine"}, announcementAtLaunch(t, sdk, "Mine"))
}

func TestNoAnnouncementShowsWhenNoneAreSet(t *testing.T) {
	sdk := orgSettingsServer(t, http.StatusOK, `{"organizationDisplayName":"Acme Corp","settings":{}}`)
	assert.Equal(t, tui.AnnouncementMsg{}, announcementAtLaunch(t, sdk))
}

func TestBlankAnnouncementsNeverShow(t *testing.T) {
	sdk := orgSettingsServer(t, http.StatusOK, `{"organizationDisplayName":"Acme Corp","settings":{}}`)
	assert.Equal(t, tui.AnnouncementMsg{}, announcementAtLaunch(t, sdk, "  ", "\n"))
}

func TestOneOfSeveralAnnouncementsShows(t *testing.T) {
	sdk := orgSettingsServer(t, http.StatusOK, `{"organizationDisplayName":"Acme Corp","settings":{"announcements":["one","two"]}}`)
	assert.Contains(t, []string{"one", "two"}, announcementAtLaunch(t, sdk).Text)
}

func TestEveryOrgSettingIsAPwCodeSetting(t *testing.T) {
	keys := map[string]reflect.Type{}
	for f := range reflect.TypeFor[settings.CodeSettings]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		keys[name] = f.Type
	}
	for f := range reflect.TypeFor[parallelworks.OrgCodeSettings]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		own, ok := keys[name]
		if !ok {
			t.Errorf("organizations set %q, which pw code's settings don't have, so it never applies", name)
			continue
		}
		assert.Equal(t, own, f.Type, "organizations set %q as a different type than pw code's settings hold it", name)
	}
}
