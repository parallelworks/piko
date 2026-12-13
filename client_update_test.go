package code

import (
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/settings"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tui"
)

func TestPwUpdateNotice(t *testing.T) {
	tests := []struct {
		name     string
		status   serverapi.Status
		wantKey  string
		wantText string
	}{
		{"current", serverapi.Status{Version: "v7.62.0"}, "", ""},
		{
			"daemon moved to a newer pw",
			serverapi.Status{Version: "v7.64.0"},
			"installed:v7.64.0", "pw v7.64.0 is installed. Type /upgrade to reopen this window on it",
		},
		{
			"installed but the daemon has not moved yet",
			serverapi.Status{Version: "v7.62.0", Update: &serverapi.PwUpdate{Version: "v7.64.0", State: serverapi.PwUpdateInstalled}},
			"installed:v7.64.0", "pw v7.64.0 is installed",
		},
		{
			"installing",
			serverapi.Status{Version: "v7.62.0", Update: &serverapi.PwUpdate{Version: "v7.64.0", State: serverapi.PwUpdateInstalling}},
			"", "",
		},
		{
			"available",
			serverapi.Status{Version: "v7.62.0", Update: &serverapi.PwUpdate{Version: "v7.64.0", State: serverapi.PwUpdateAvailable}},
			"available:v7.64.0", "pw v7.64.0 is available. Type /upgrade to install it.",
		},
		{
			"canary build available",
			serverapi.Status{Version: "v7.62.0", Update: &serverapi.PwUpdate{Version: "v7.62.0", Canary: true, State: serverapi.PwUpdateAvailable}},
			"available:v7.62.0", "A newer canary build of pw is available. Type /upgrade to install it.",
		},
		{
			"needs an administrator",
			serverapi.Status{Version: "v7.62.0", Update: &serverapi.PwUpdate{Version: "v7.64.0", State: serverapi.PwUpdateNeedsAdmin, Path: "/usr/local/bin/pw", Host: "platform.example.com"}},
			"admin:v7.64.0", "only an administrator can replace /usr/local/bin/pw",
		},
		{
			"an administrator's upgrade, as pw's host tells it",
			serverapi.Status{Version: "v7.62.0", Update: &serverapi.PwUpdate{Version: "v7.64.0", State: serverapi.PwUpdateNeedsAdmin, Path: "/usr/local/bin/pw", Host: "platform.example.com"}},
			"admin:v7.64.0", "/usr/local/bin/pw. Ask an administrator to install v7.64.0 from platform.example.com.",
		},
		{
			"an administrator's canary upgrade",
			serverapi.Status{Version: "v7.62.0", Update: &serverapi.PwUpdate{Version: "v7.62.0", Canary: true, State: serverapi.PwUpdateNeedsAdmin, Path: "/usr/local/bin/pw", Host: "canary.example.com"}},
			"admin:v7.62.0", "Ask an administrator to install the canary build v7.62.0 from canary.example.com.",
		},
		{
			"replaced under a daemon that cannot move yet",
			serverapi.Status{Version: "v7.62.0", Health: serverapi.HealthExecutableReplaced},
			"replaced", "once no session is open",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status := tt.status
			key, text := pwUpdateNotice(pwVersion{"v7.62.0", "v7.62.0-build.3"}, &status)
			if key != tt.wantKey || !strings.Contains(text, tt.wantText) {
				t.Fatalf("pwUpdateNotice() = %q, %q; want key %q and text containing %q", key, text, tt.wantKey, tt.wantText)
			}
		})
	}
}

func TestWithStatusUpdatePutsTheWindowUnderTheVersion(t *testing.T) {
	output, err := handleStatus(t.Context(), NewAgent(AgentConfig{Model: "me:test/model", Workspace: t.TempDir()}), "")
	if err != nil {
		t.Fatal(err)
	}
	status := &serverapi.Status{Version: "v7.64.0", Update: &serverapi.PwUpdate{Version: "v7.65.0", State: serverapi.PwUpdateAvailable}}
	lines := strings.Split(withStatusUpdate(output, pwVersion{"v7.62.0", "v7.62.0-build.3"}, status), "\n")
	if !strings.HasPrefix(lines[0], "Version:") ||
		lines[1] != "Window:      v7.62.0 (type /upgrade to use v7.64.0)" ||
		lines[2] != "Update:      v7.65.0 available; type /upgrade" {
		t.Fatalf("status lines = %q", lines[:3])
	}
}

func TestWithStatusUpdateLeavesAMatchingWindowAlone(t *testing.T) {
	output := "Version:     v7.62.0\nWorkspace:   /repo\n"
	if got := withStatusUpdate(output, pwVersion{"v7.62.0", "v7.62.0-build.3"}, &serverapi.Status{Version: "v7.62.0", BuildVersion: "v7.62.0-build.3"}); got != output {
		t.Fatalf("withStatusUpdate() = %q, want it unchanged", got)
	}
}

// Canary builds share a release, so a window and its daemon there are told apart by build.
func TestPwUpdateNoticeTellsCanaryBuildsApart(t *testing.T) {
	window := pwVersion{"v7.142.0", "v7.142.0-build.3"}
	moved := &serverapi.Status{Version: "v7.142.0", BuildVersion: "v7.142.0-build.4"}
	if key, text := pwUpdateNotice(window, moved); key != "installed:v7.142.0-build.4" || !strings.Contains(text, "pw v7.142.0-build.4 is installed") {
		t.Fatalf("after the daemon moved to a newer build: %q, %q", key, text)
	}
	if lines := statusUpdateLines(window, moved); len(lines) != 1 || lines[0] != "Window:      v7.142.0-build.3 (type /upgrade to use v7.142.0-build.4)" {
		t.Fatalf("status lines = %q", lines)
	}

	same := &serverapi.Status{Version: "v7.142.0", BuildVersion: "v7.142.0-build.3"}
	if key, _ := pwUpdateNotice(window, same); key != "" {
		t.Fatalf("a daemon on the window's own build gave notice %q", key)
	}
	if lines := statusUpdateLines(window, same); len(lines) != 0 {
		t.Fatalf("status lines for the window's own build = %q", lines)
	}

	// A daemon from before buildVersion is told apart by release alone, as before.
	older := &serverapi.Status{Version: "v7.142.0"}
	if key, _ := pwUpdateNotice(window, older); key != "" {
		t.Fatalf("a daemon reporting no build gave notice %q", key)
	}
}

// A window opened on the pw its daemon installed, while the daemon still runs the old one, is not told to reopen.
func TestPwUpdateNoticeSparesAWindowAlreadyOnTheUpdate(t *testing.T) {
	window := pwVersion{"v7.64.0", "v7.64.0"}
	status := &serverapi.Status{Version: "v7.62.0", BuildVersion: "v7.62.0", Health: serverapi.HealthExecutableReplaced, Update: &serverapi.PwUpdate{Version: "v7.64.0", State: serverapi.PwUpdateInstalled}}
	if key, _ := pwUpdateNotice(window, status); key != "replaced" {
		t.Fatalf("pwUpdateNotice() key = %q, want replaced", key)
	}
	if lines := statusUpdateLines(window, status); len(lines) != 1 || !strings.HasPrefix(lines[0], "Window:") {
		t.Fatalf("status lines = %q, want only the window's", lines)
	}

	canary := pwVersion{"v7.142.0", "v7.142.0-build.4"}
	status = &serverapi.Status{Version: "v7.142.0", BuildVersion: "v7.142.0-build.3", Update: &serverapi.PwUpdate{Version: "v7.142.0-build.4", Canary: true, State: serverapi.PwUpdateInstalled}}
	if key, _ := pwUpdateNotice(canary, status); key != "" {
		t.Fatalf("pwUpdateNotice() for a canary window on the installed build = %q", key)
	}
}

// The notice a canary daemon gave when it installed a build of a newer release is not given again once it moves to it.
func TestPwUpdateNoticeKeepsItsKeyOnceTheDaemonMoves(t *testing.T) {
	window := pwVersion{"v7.142.0", "v7.142.0-build.9"}
	installed, _ := pwUpdateNotice(window, &serverapi.Status{Version: "v7.142.0", BuildVersion: "v7.142.0-build.9", Update: &serverapi.PwUpdate{Version: "v7.143.0-build.1", Canary: true, State: serverapi.PwUpdateInstalled}})
	moved, _ := pwUpdateNotice(window, &serverapi.Status{Version: "v7.143.0", BuildVersion: "v7.143.0-build.1"})
	if installed == "" || installed != moved {
		t.Fatalf("key once installed = %q, once the daemon moved = %q; want one key", installed, moved)
	}
}

// The row a member toggles keeps the organization's value, as the Co-authored-by trailer's does.
func TestSetAutoUpdateKeepsTheOrganizationsValue(t *testing.T) {
	setTestHome(t)
	resetOrgSettings(t)
	setOrgSettings(t, `{"autoUpdate":true}`)
	r := &ClientRunner{ctx: t.Context(), ui: make(chan any, 4)}

	r.SetAutoUpdate(false)

	if saved := settings.LoadCode().AutoUpdate; saved != nil {
		t.Fatalf("saved autoUpdate %v over the organization's", *saved)
	}
	if !r.AutoUpdateEnabled() {
		t.Fatal("AutoUpdateEnabled() = false under the organization's true")
	}
	select {
	case msg := <-r.ui:
		notice, ok := msg.(tui.AmbientNoticeMsg)
		if !ok || !notice.Warn || notice.Text != "Your organization sets whether pw updates automatically." {
			t.Fatalf("told the window %#v", msg)
		}
	default:
		t.Fatal("the window wasn't told why the row didn't change")
	}
}

func TestSetAutoUpdateSavesTheMembersOwnChoice(t *testing.T) {
	setTestHome(t)
	resetOrgSettings(t)
	r := &ClientRunner{ctx: t.Context(), ui: make(chan any, 4)}

	r.SetAutoUpdate(false)

	if saved := settings.LoadCode().AutoUpdate; saved == nil || *saved {
		t.Fatalf("saved autoUpdate = %v, want false", saved)
	}
	if r.AutoUpdateEnabled() {
		t.Fatal("AutoUpdateEnabled() = true after the member turned it off")
	}
}
