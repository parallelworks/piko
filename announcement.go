package code

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
	"github.com/parallelworks/core/cmd/cli/settings"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

const orgSettingsTimeout = 10 * time.Second

// fetchOrgSettings reads what the user's organization sets for pw code, keyed as the settings file is; any failure sets nothing.
func fetchOrgSettings(ctx context.Context, sdk *parallelworks.Client) (orgName string, org settings.CodeSettings) {
	ctx, cancel := context.WithTimeout(ctx, orgSettingsTimeout)
	defer cancel()
	resp, err := sdk.GetCodeSettings(ctx)
	if err != nil {
		return "", settings.CodeSettings{}
	}
	raw, err := json.Marshal(resp.Settings)
	if err != nil || json.Unmarshal(raw, &org) != nil {
		return "", settings.CodeSettings{}
	}
	return resp.OrganizationDisplayName, org
}

// launchAnnouncement picks this launch's announcement, crediting the organization when it is the organization's.
func launchAnnouncement(own settings.CodeSettings, orgName string, org settings.CodeSettings) tui.AnnouncementMsg {
	texts, from := own.Announcements, ""
	if len(org.Announcements) > 0 {
		texts, from = org.Announcements, orgName
	}
	texts = slices.DeleteFunc(slices.Clone(texts), func(text string) bool { return strings.TrimSpace(text) == "" })
	if len(texts) == 0 {
		return tui.AnnouncementMsg{}
	}
	return tui.AnnouncementMsg{From: from, Text: texts[rand.N(len(texts))]}
}
