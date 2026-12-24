package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// codeWithUnknownKeys holds, beside settings this binary knows, keys a binary built with another backend writes: one
// at the top and one under each object piko edits.
const codeWithUnknownKeys = `{
  "otherBackend": {"account": "work", "models": ["a", "b"]},
  "model": "o:p/m",
  "claudeAccount": "work",
  "antigravityAccount": "work",
  "permissions": {"allow": ["ReadFile"], "otherRule": ["x"]},
  "remoteControl": {"start": true, "otherRemote": 1},
  "codeReview": {"level": "high", "otherReview": "y"},
  "sandbox": {"enabled": true, "required": true, "otherSandbox": {"net": false}},
  "worktree": {"baseRef": "head", "otherWorktree": true},
  "mcpServers": {"docs": {"command": "docs-mcp", "otherServer": 2}, "gone": {"command": "gone-mcp"}}
}`

var unknownCodeKeys = [][]string{
	{"otherBackend"},
	{"permissions", "otherRule"},
	{"remoteControl", "otherRemote"},
	{"codeReview", "otherReview"},
	{"sandbox", "otherSandbox"},
	{"worktree", "otherWorktree"},
	{"mcpServers", "docs", "otherServer"},
}

func jsonAt(data []byte, keys []string) (json.RawMessage, bool) {
	value := json.RawMessage(data)
	for _, key := range keys {
		var object map[string]json.RawMessage
		if json.Unmarshal(value, &object) != nil {
			return nil, false
		}
		var ok bool
		if value, ok = object[key]; !ok {
			return nil, false
		}
	}
	return value, true
}

func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}

func requireKept(t *testing.T, before, after []byte, unknown [][]string) {
	t.Helper()
	if bytes.Equal(before, after) {
		t.Fatal("nothing was saved")
	}
	for _, keys := range unknown {
		want, _ := jsonAt(before, keys)
		got, ok := jsonAt(after, keys)
		if !ok {
			t.Errorf("%v was dropped:\n%s", keys, after)
			continue
		}
		if !sameJSON(t, want, got) {
			t.Errorf("%v = %s, want %s", keys, got, want)
		}
	}
}

func TestCodeSavesKeepWhatThisBinaryDoesNotKnow(t *testing.T) {
	clearReview := func(CodeReviewSettings) CodeReviewSettings { return CodeReviewSettings{} }
	for _, tc := range []struct {
		name string
		save func(t *testing.T) error
	}{
		{"SaveCodeModel", func(*testing.T) error { return SaveCodeModel("o:p/n") }},
		{"SaveCodeAllocation", func(*testing.T) error { return SaveCodeAllocation("alloc") }},
		{"SaveCodeEffort", func(*testing.T) error { return SaveCodeEffort("high") }},
		{"SaveCodeReview", func(*testing.T) error {
			return SaveCodeReview(func(r CodeReviewSettings) CodeReviewSettings { r.MaxFindings = "5"; return r })
		}},
		{"SaveCodeReview clearing it", func(*testing.T) error { return SaveCodeReview(clearReview) }},
		{"SaveCodePermissionMode", func(*testing.T) error { return SaveCodePermissionMode("auto") }},
		{"SaveCodeRemoteNewSessions", func(*testing.T) error { return SaveCodeRemoteNewSessions(true) }},
		{"SaveCodeRemoteStart", func(*testing.T) error { return SaveCodeRemoteStart(false) }},
		{"SaveCodeRemoteMaxPermissionMode", func(*testing.T) error { return SaveCodeRemoteMaxPermissionMode("auto") }},
		{"SaveCodeRemoteSelfConnect", func(*testing.T) error { return SaveCodeRemoteSelfConnect(true) }},
		{"SaveCodeRemoteControl clearing it", func(*testing.T) error {
			return SaveCodeRemoteControl(func(r *RemoteControlSettings) { *r = RemoteControlSettings{} })
		}},
		{"SaveCodeDisableSubagents", func(*testing.T) error { return SaveCodeDisableSubagents(true) }},
		{"SaveCodeSubagentModel", func(*testing.T) error { return SaveCodeSubagentModel("o:p/s") }},
		{"SaveCodeSubagentConcurrency", func(*testing.T) error { return SaveCodeSubagentConcurrency(3) }},
		{"SaveCodeSubagentDailyLimit", func(*testing.T) error { return SaveCodeSubagentDailyLimit(500) }},
		{"SaveCodeSubagentDepth", func(*testing.T) error { return SaveCodeSubagentDepth(2) }},
		{"SaveCodeSessionRetentionDays", func(*testing.T) error { return SaveCodeSessionRetentionDays(30) }},
		{"SaveCodeAutoCompactWindow", func(*testing.T) error { return SaveCodeAutoCompactWindow(100_000) }},
		{"UpdateCodeRules", func(*testing.T) error {
			return UpdateCodeRules("deny", func(rules []string) []string { return append(rules, "Bash(rm:*)") })
		}},
		{"UpdateCodeRules clearing the last rule", func(*testing.T) error {
			return UpdateCodeRules("allow", func([]string) []string { return nil })
		}},
		{"SaveCodeIncludeCoAuthoredBy", func(*testing.T) error { return SaveCodeIncludeCoAuthoredBy(false) }},
		{"SaveCodeAutoScroll", func(*testing.T) error { return SaveCodeAutoScroll(false) }},
		{"SaveCodeMouseClicks", func(*testing.T) error { return SaveCodeMouseClicks(false) }},
		{"SaveCodeRecap", func(*testing.T) error { return SaveCodeRecap(false) }},
		{"SaveCodeAutoUpdate", func(*testing.T) error { return SaveCodeAutoUpdate(false) }},
		{"SaveCodeAgentsGrouping", func(*testing.T) error { return SaveCodeAgentsGrouping("status") }},
		{"SaveCodeReduceMotion", func(*testing.T) error { return SaveCodeReduceMotion(true) }},
		{"UpdateCodeTrustedSkills", func(*testing.T) error {
			return UpdateCodeTrustedSkills(func(s []TrustedSkill) []TrustedSkill {
				return append(s, TrustedSkill{Directory: "/s", SHA256: "abc"})
			})
		}},
		{"UpdateCodeDisabledSkills", func(*testing.T) error {
			return UpdateCodeDisabledSkills(func(s []DisabledSkill) []DisabledSkill {
				return append(s, DisabledSkill{Name: "deploy", Source: "project", Directory: "/d"})
			})
		}},
		{"SaveCodeClaudeAccount", func(*testing.T) error { return SaveCodeClaudeAccount("home") }},
		{"ForgetCodeClaudeAccount", func(*testing.T) error { return ForgetCodeClaudeAccount("work") }},
		{"SaveCodeAntigravityAccount", func(*testing.T) error { return SaveCodeAntigravityAccount("home") }},
		{"ForgetCodeAntigravityAccount", func(*testing.T) error { return ForgetCodeAntigravityAccount("work") }},
		{"SaveCodeClaudeModel", func(*testing.T) error { return SaveCodeClaudeModel("opus") }},
		{"SaveWorkspaceSettingsTrust", func(t *testing.T) error {
			workspace := t.TempDir()
			writeText(t, ProjectSettingsPath(workspace, settingsFileName), `{}`)
			return SaveWorkspaceSettingsTrust(workspace, true)
		}},
		{"UpsertMCPServerAt", func(t *testing.T) error {
			return UpsertMCPServerAt(t.Context(), codePath(t), "new", MCPServerConfig{Command: "new-mcp"})
		}},
		{"RemoveMCPServerAt", func(t *testing.T) error {
			_, err := RemoveMCPServerAt(t.Context(), codePath(t), "gone")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			xdgHome(t)
			path := codePath(t)
			writeText(t, path, codeWithUnknownKeys)
			if err := tc.save(t); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			requireKept(t, []byte(codeWithUnknownKeys), after, unknownCodeKeys)
		})
	}
}

func codePath(t *testing.T) string {
	t.Helper()
	path, err := FilePath()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWorkspaceSettingsSavesKeepWhatThisBinaryDoesNotKnow(t *testing.T) {
	const withRules = `{"otherBackend": {"account": "work"}, "permissions": {"allow": ["ReadFile"], "otherRule": ["x"]}}`
	const withServers = `{"otherBackend": {"account": "work"}, "mcpServers": {"docs": {"command": "docs-mcp", "otherServer": 2}}}`
	addRule := func(rules []string) []string { return append(rules, "GrepSearch") }
	for _, tc := range []struct {
		name, file, content string
		unknown             [][]string
		save                func(ctx context.Context, workspace string) error
	}{
		{"SaveWorkspaceRules in settings.json", settingsFileName, withRules, [][]string{{"otherBackend"}, {"permissions", "otherRule"}}, func(ctx context.Context, workspace string) error {
			return SaveWorkspaceRules(ctx, workspace, settingsFileName, "allow", addRule)
		}},
		{"SaveWorkspaceRules in settings.local.json", localSettingsFileName, withRules, [][]string{{"otherBackend"}, {"permissions", "otherRule"}}, func(ctx context.Context, workspace string) error {
			return SaveWorkspaceRules(ctx, workspace, localSettingsFileName, "allow", addRule)
		}},
		{"UpsertMCPServerAt in .mcp.json", ".mcp.json", withServers, [][]string{{"otherBackend"}, {"mcpServers", "docs", "otherServer"}}, func(ctx context.Context, workspace string) error {
			return UpsertMCPServerAt(ctx, filepath.Join(workspace, ".mcp.json"), "new", MCPServerConfig{Command: "new-mcp"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			xdgHome(t)
			workspace := t.TempDir()
			path := filepath.Join(workspace, tc.file)
			if tc.file != ".mcp.json" {
				path = ProjectSettingsPath(workspace, tc.file)
			}
			writeText(t, path, tc.content)
			if err := tc.save(t.Context(), workspace); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			requireKept(t, []byte(tc.content), after, tc.unknown)
		})
	}
}

// A settings save leaves mcpServers as the file spells it, while a member spelling any other setting in another case
// gives way to the saved value, as a read takes it for that setting.
func TestCodeSaveTreatsAKeyInAnotherCaseAsTheSetting(t *testing.T) {
	xdgHome(t)
	path := codePath(t)
	writeText(t, path, `{"MCPServers": {"a": {"command": "a"}}, "Effort": "low", "other": 1}`)
	noSaveErr(t, SaveCodeEffort("high"))
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "MCPServers": {
    "a": {
      "command": "a"
    }
  },
  "effort": "high",
  "other": 1
}`
	if string(got) != want {
		t.Errorf("code.json =\n%s\nwant\n%s", got, want)
	}
	if c := LoadCode(); c.Effort != "high" || c.MCPServers["a"].Command != "a" {
		t.Errorf("settings after the save = %+v", c)
	}
}

// codeWithKnownKeys holds only settings this binary knows, with nested objects whose keys are not in sorted order.
const codeWithKnownKeys = `{
  "model": "o:p/m",
  "effort": "low",
  "remoteControl": {"newSessions": true, "start": true, "maxPermissionMode": "auto", "selfConnect": false},
  "sandbox": {"required": true, "requireFullForWeb": true, "enabled": true, "allowLocalhost": false},
  "permissions": {"allow": ["ReadFile"], "deny": ["Bash(rm:*)"], "additionalDirectories": ["/data"]},
  "codeReview": {"level": "high", "maxFindings": "5"},
  "worktree": {"baseRef": "head"},
  "mcpServers": {"docs": {"command": "docs-mcp", "timeout": "60s"}},
  "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "true"}]}]},
  "trustedSkills": [{"directory": "/s", "sha256": "abc"}],
  "agentsKeymap": {"open_agents": ["ctrl+a"]}
}`

const codeWithKnownKeysAfterEffort = `{
  "agentsKeymap": {
    "open_agents": [
      "ctrl+a"
    ]
  },
  "codeReview": {
    "level": "high",
    "maxFindings": "5"
  },
  "effort": "high",
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "true"
          }
        ]
      }
    ]
  },
  "mcpServers": {
    "docs": {
      "command": "docs-mcp",
      "timeout": "60s"
    }
  },
  "model": "o:p/m",
  "permissions": {
    "additionalDirectories": [
      "/data"
    ],
    "allow": [
      "ReadFile"
    ],
    "deny": [
      "Bash(rm:*)"
    ]
  },
  "remoteControl": {
    "newSessions": true,
    "start": true,
    "maxPermissionMode": "auto",
    "selfConnect": false
  },
  "sandbox": {
    "required": true,
    "requireFullForWeb": true,
    "enabled": true,
    "allowLocalhost": false
  },
  "trustedSkills": [
    {
      "directory": "/s",
      "sha256": "abc"
    }
  ],
  "worktree": {
    "baseRef": "head"
  }
}`

const codeWithKnownKeysAfterClearing = `{
  "agentsKeymap": {
    "open_agents": [
      "ctrl+a"
    ]
  },
  "effort": "high",
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "true"
          }
        ]
      }
    ]
  },
  "mcpServers": {
    "docs": {
      "command": "docs-mcp",
      "timeout": "60s"
    }
  },
  "model": "o:p/m",
  "remoteControl": {},
  "sandbox": {
    "required": true,
    "requireFullForWeb": true,
    "enabled": true,
    "allowLocalhost": false
  },
  "trustedSkills": [
    {
      "directory": "/s",
      "sha256": "abc"
    }
  ],
  "worktree": {
    "baseRef": "head"
  }
}`

// The outputs are what pw wrote before it kept keys it doesn't know: a file holding none is written as it always was.
func TestCodeSavesWriteKnownSettingsAsBefore(t *testing.T) {
	xdgHome(t)
	path := codePath(t)
	writeText(t, path, codeWithKnownKeys)
	check := func(want string) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("code.json =\n%s\nwant\n%s", got, want)
		}
	}
	noSaveErr(t, SaveCodeEffort("high"))
	check(codeWithKnownKeysAfterEffort)

	for _, key := range []string{"allow", "deny", AdditionalDirectoriesKey} {
		noSaveErr(t, UpdateCodeRules(key, func([]string) []string { return nil }))
	}
	noSaveErr(t, SaveCodeReview(func(CodeReviewSettings) CodeReviewSettings { return CodeReviewSettings{} }))
	noSaveErr(t, SaveCodeRemoteControl(func(r *RemoteControlSettings) { *r = RemoteControlSettings{} }))
	check(codeWithKnownKeysAfterClearing)
}
