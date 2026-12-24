package piko

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/fakeagy"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

var everyBuiltinCommand = []string{
	"add-dir", "agents", "allocation", "antigravity", "approve", "archive", "auth", "autocompact", "branch", "claude-code", "clear", "compact",
	"cost", "diff", "effort", "fork", "goal", "help", "hooks", "loop", "mcp", "model", "permissions", "plan", "recap",
	"remote-control", "rename", "resume", "retry", "rewind", "settings", "skills", "status", "subtask", "tasks", "upgrade",
	"usage", "version", "web",
}

func commandNames(commands []serverapi.SlashCommand) []string {
	names := make([]string, len(commands))
	for i, c := range commands {
		names[i] = c.Name
	}
	return names
}

func TestSlashCommandsOnEachBackend(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	installAgyTestBinary(t, fakeagy.Script{})
	t.Setenv("PW_CLAUDE_USAGE_JSON", claudeUsageFixture)
	subject := "user:owner@platform.test"
	previous := currentPlatformSubject
	currentPlatformSubject = func() string { return subject }
	t.Cleanup(func() { currentPlatformSubject = previous })

	for _, tc := range []struct {
		model   string
		refused []string
		status  string
		account string
		usage   string
	}{
		{model: "o:p/m", status: "\nModel:       o:p/m\nEffort:      high\nPermissions:", usage: "This model's provider doesn't report usage."},
		{model: "claude-code/opus", refused: []string{"allocation"}, status: "\nModel:       claude-code/opus\nAccount:     default\nEffort:      high\nPermissions:", account: "default", usage: "Claude Code account: default\n\nProvider usage"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			subject = "user:owner@platform.test"
			ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: tc.model, RemoteControl: new(true), PermissionMode: "accept-edits"}, false, false)
			require.NoError(t, err)
			skipModelMetadata(ls.agent)
			agent := ls.agent
			offered := slices.DeleteFunc(slices.Clone(everyBuiltinCommand), func(name string) bool { return slices.Contains(tc.refused, name) })
			offered = append(offered, "activate", "code-review", "diagnose-run", "security-review")

			require.Equal(t, offered, commandNames(agent.PaletteCommands()))
			require.Contains(t, agent.PaletteCommands(), serverapi.SlashCommand{
				Name:        "web",
				Description: "Get a link to continue this session in the web app",
				Usage:       "/web",
			})
			require.Contains(t, agent.PaletteCommands(), serverapi.SlashCommand{
				Name:        "claude-code",
				Description: "Manage local Claude Code accounts and subscription usage",
				Usage:       "/claude-code [login <name>|use [--all] <name>|remove <name>]",
			})
			require.Equal(t, offered, commandNames(rig.runner(t, ls.id).PaletteCommands()))
			for _, remoteUser := range []string{"", "owner"} {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/sessions/"+ls.id+"/palette", nil)
				if remoteUser != "" {
					req.Header.Set("X-PW-User", remoteUser)
				}
				recorder := httptest.NewRecorder()
				rig.server.handler().ServeHTTP(recorder, req)
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				var palette serverapi.Palette
				require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &palette))
				require.Equal(t, offered, commandNames(palette.Commands), "remote user %q", remoteUser)
			}

			help, err := agent.HandleSlashCommand(t.Context(), "help", "")
			require.NoError(t, err)
			var helped []string
			for line := range strings.Lines(help) {
				if label, ok := strings.CutPrefix(line, "  /"); ok {
					helped = append(helped, strings.Fields(label)[0])
				}
			}
			require.Equal(t, everyBuiltinCommand, helped, "/help lists every built-in on every backend")
			require.Contains(t, help, "/claude-code [login <name>|use [--all] <name>|remove <name>]  ")
			require.Contains(t, help, "  Manage local Claude Code accounts and subscription usage\n")

			cancelled, cancel := context.WithCancel(t.Context())
			cancel()
			for _, name := range everyBuiltinCommand {
				_, err := agent.HandleSlashCommand(cancelled, name, "")
				found, isProblem := errors.AsType[*problem.Problem](err)
				refusal := "/" + name + " is not supported in Claude subscription sessions yet"
				if slices.Contains(tc.refused, name) {
					require.True(t, isProblem, "/%s: %v", name, err)
					require.Equal(t, problems.CommandUnavailable.Code, found.Code)
					require.EqualError(t, err, refusal)
					continue
				}
				if err != nil {
					require.NotEqual(t, refusal, err.Error(), "/%s was refused", name)
				}
			}

			require.Equal(t, []string{"loop"}, slices.DeleteFunc(agent.SlashPromptNames(), func(name string) bool { return !isReservedSlashName(name) }))
			require.True(t, agent.HasSlashPrompt("loop"))
			require.False(t, agent.HasSlashPrompt("allocation"))
			directive, ok := agent.ResolvePromptCommand(t.Context(), "loop", "5m check the build")
			require.True(t, ok)
			require.Contains(t, directive, "5m check the build")
			_, ok = agent.ResolvePromptCommand(t.Context(), "allocation", "")
			require.False(t, ok)

			status, err := agent.HandleSlashCommand(t.Context(), "status", "")
			require.NoError(t, err)
			require.Contains(t, status, tc.status)
			require.Equal(t, tc.account, statusReport(t.Context(), agent).ClaudeAccount, "the status panel reads the account from the report")

			usage, err := agent.HandleSlashCommand(t.Context(), "usage", "")
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(usage, tc.usage), usage)

			command := func(name string) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/sessions/"+ls.id+"/commands", strings.NewReader(`{"name":"`+name+`","args":""}`))
				req.Header.Set("X-PW-User", "owner")
				req.Header.Set("Content-Type", "application/json")
				recorder := httptest.NewRecorder()
				rig.server.handler().ServeHTTP(recorder, req)
				return recorder
			}
			hostOnly := command("claude-code")
			require.Equal(t, http.StatusForbidden, hostOnly.Code, hostOnly.Body.String())
			require.Contains(t, hostOnly.Body.String(), "sign in to Claude Code on the machine hosting the session")
			subject = "user:someone-else@platform.test"
			foreign := command("claude-code")
			require.Equal(t, http.StatusForbidden, foreign.Code, foreign.Body.String())
			require.Contains(t, foreign.Body.String(), problems.OwnerMismatch.Code)
			retry := command("retry")
			require.Equal(t, http.StatusForbidden, retry.Code, retry.Body.String())
			require.Contains(t, retry.Body.String(), problems.OwnerMismatch.Code)
			require.Equal(t, http.StatusOK, command("version").Code, "/version does not require ownership")
		})
	}
}
