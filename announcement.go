package code

import (
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

// launchAnnouncement picks this launch's announcement; from names the organization when the announcements are its.
func launchAnnouncement(s settings.CodeSettings, from string) tui.AnnouncementMsg {
	texts := slices.DeleteFunc(slices.Clone(s.Announcements), func(text string) bool { return strings.TrimSpace(text) == "" })
	if len(texts) == 0 {
		return tui.AnnouncementMsg{}
	}
	return tui.AnnouncementMsg{From: from, Text: texts[rand.N(len(texts))]}
}
