package piko

import (
	"net/http"
	"testing"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/tui"
	"github.com/parallelworks/piko/settings"
	parallelworks "github.com/parallelworks/sdk/go/v8"
	"github.com/stretchr/testify/assert"
)

func announcementAtLaunch(t *testing.T, sdk *parallelworks.Client, own ...string) tui.AnnouncementMsg {
	t.Helper()
	resetOrgSettings(t)
	config.Organization.Fetch(t.Context(), sdk)
	s := settings.CodeSettings{Announcements: own}
	config.Organization.Apply(&s)
	return launchAnnouncement(s, config.Organization.CreditFor("announcements"))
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
