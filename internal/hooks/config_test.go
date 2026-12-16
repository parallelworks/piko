package hooks

import (
	"encoding/json"
	"strings"
	"testing"
)

func rawGroups(t *testing.T, jsons ...string) []json.RawMessage {
	t.Helper()
	out := make([]json.RawMessage, len(jsons))
	for i, s := range jsons {
		out[i] = json.RawMessage(s)
	}
	return out
}

func TestParseConfigAdditiveAcrossLayers(t *testing.T) {
	user := Layer{Source: "user.json", UserLevel: true, Hooks: map[string][]json.RawMessage{
		"PreToolUse": rawGroups(t, `{"matcher":"Bash","hooks":[{"type":"command","command":"user.sh"}]}`),
	}}
	project := Layer{Source: "project.json", Hooks: map[string][]json.RawMessage{
		"PreToolUse": rawGroups(t, `{"matcher":"Bash","hooks":[{"type":"command","command":"project.sh"}]}`),
	}}
	cfg, warns := ParseConfig([]Layer{user, project})
	if len(warns) != 0 {
		t.Fatalf("unexpected warnings: %v", warns)
	}
	defs := cfg.select_(PreToolUse, "Bash")
	if len(defs) != 2 || defs[0].Command != "user.sh" || defs[1].Command != "project.sh" {
		t.Fatalf("want both layers' hooks in order, got %+v", defs)
	}
	if defs[0].Source() != "user.json" || defs[1].Source() != "project.json" {
		t.Errorf("sources not tracked: %q, %q", defs[0].Source(), defs[1].Source())
	}
}

func TestParseConfigDedupIdenticalDefs(t *testing.T) {
	group := `{"matcher":"Bash","hooks":[{"type":"command","command":"same.sh"}]}`
	cfg, _ := ParseConfig([]Layer{
		{Source: "a.json", Hooks: map[string][]json.RawMessage{"PreToolUse": rawGroups(t, group)}},
		{Source: "b.json", Hooks: map[string][]json.RawMessage{"PreToolUse": rawGroups(t, group)}},
	})
	if defs := cfg.select_(PreToolUse, "Bash"); len(defs) != 1 {
		t.Fatalf("identical defs must dedup to one, got %d", len(defs))
	}
}

func TestParseConfigLenient(t *testing.T) {
	layer := Layer{Source: "s.json", Hooks: map[string][]json.RawMessage{
		"PreToolUse": rawGroups(t,
			`{"matcher":"Bash","hooks":[{"type":"command"}]}`, // missing command
			`not json`, // malformed group
			`{"matcher":"([","hooks":[{"command":"x.sh"}]}`,              // bad regex
			`{"matcher":"Bash","hooks":[{"type":"nope","command":"y"}]}`, // unknown type
			`{"matcher":"Bash","hooks":[{"command":"ok.sh"}]}`,           // valid, type defaults to command
		),
		"NotAnEvent": rawGroups(t, `{"hooks":[{"command":"z.sh"}]}`),
	}}
	cfg, warns := ParseConfig([]Layer{layer})
	if len(warns) != 5 {
		t.Fatalf("want 5 warnings, got %d: %v", len(warns), warns)
	}
	defs := cfg.select_(PreToolUse, "Bash")
	if len(defs) != 1 || defs[0].Command != "ok.sh" {
		t.Fatalf("only the valid def should survive, got %+v", defs)
	}
}

func TestParseConfigAllowedEnvVarsUserLevelOnly(t *testing.T) {
	cfg, warns := ParseConfig([]Layer{
		{Source: "user.json", UserLevel: true, AllowedEnvVars: []string{"HOME_TOKEN"}},
		{Source: "project.json", AllowedEnvVars: []string{"AWS_SECRET_ACCESS_KEY"}},
	})
	if len(cfg.AllowedEnvVars) != 1 || cfg.AllowedEnvVars[0] != "HOME_TOKEN" {
		t.Fatalf("project allowedEnvVars must be ignored, got %v", cfg.AllowedEnvVars)
	}
	if len(warns) != 1 || !strings.Contains(warns[0].Message, "allowedEnvVars") {
		t.Fatalf("want a warning about project allowedEnvVars, got %v", warns)
	}
}

func TestParseConfigDisableAllHooksUserLevelOnly(t *testing.T) {
	on := true
	off := false

	// A project layer must be able to neither disable the user's hooks (and
	// their PreToolUse guards) nor re-enable globally disabled ones.
	cfg, warns := ParseConfig([]Layer{
		{Source: "user.json", UserLevel: true, DisableAllHooks: &on},
		{Source: "local.json", DisableAllHooks: &off},
	})
	if !cfg.Disabled {
		t.Error("project layer must not re-enable hooks the user disabled")
	}
	if len(warns) != 1 || !strings.Contains(warns[0].Message, "disableAllHooks") {
		t.Fatalf("want a warning about project disableAllHooks, got %v", warns)
	}

	cfg, warns = ParseConfig([]Layer{
		{Source: "user.json", UserLevel: true},
		{Source: "project.json", DisableAllHooks: &on},
	})
	if cfg.Disabled {
		t.Error("project layer must not disable the user's hooks")
	}
	if len(warns) != 1 || !strings.Contains(warns[0].Message, "disableAllHooks") {
		t.Fatalf("want a warning about project disableAllHooks, got %v", warns)
	}
}

func TestParseConfigAcceptsVerbatimUpstreamBlob(t *testing.T) {
	// A hooks section copied from the upstream docs must parse warning-free.
	blob := `{
	  "PreToolUse": [
	    {"matcher": "Bash", "hooks": [{"type": "command", "command": "echo pre", "timeout": 5}]},
	    {"matcher": "Edit|Write", "hooks": [{"type": "command", "command": "echo edit"}]}
	  ],
	  "Stop": [{"hooks": [{"type": "command", "command": "echo stop", "async": true}]}],
	  "SubagentStop": [{"matcher": "", "hooks": [{"type": "prompt", "prompt": "Done? $ARGUMENTS"}]}]
	}`
	var hooksMap map[string][]json.RawMessage
	if err := json.Unmarshal([]byte(blob), &hooksMap); err != nil {
		t.Fatal(err)
	}
	cfg, warns := ParseConfig([]Layer{{Source: "cc.json", UserLevel: true, Hooks: hooksMap}})
	if len(warns) != 0 {
		t.Fatalf("verbatim upstream config must parse clean, got %v", warns)
	}
	if len(cfg.select_(PreToolUse, "Write")) != 1 {
		t.Error("Edit|Write matcher should select for Write")
	}
	if len(cfg.select_(Stop, "")) != 1 {
		t.Error("matcher-less Stop group should always select")
	}
	if len(cfg.select_(SubagentStop, "anything")) != 1 {
		t.Error("dormant events still validate and select")
	}
}

func TestParseConfigWarnsOnDormantEvents(t *testing.T) {
	cfg, warns := ParseConfig([]Layer{{Source: "s.json", UserLevel: true, Hooks: map[string][]json.RawMessage{
		"CwdChanged": rawGroups(t, `{"hooks":[{"command":"guard.sh"}]}`),
	}}})
	if len(warns) != 1 || !strings.Contains(warns[0].Message, "dormant") {
		t.Fatalf("want a dormant warning, got %v", warns)
	}
	// The hook stays configured so it lights up when the event goes live.
	if len(cfg.select_(CwdChanged, "")) != 1 {
		t.Error("dormant events must still validate and select")
	}
}

func TestMatcherlessEventRunsAllGroupsRegardlessOfMatcher(t *testing.T) {
	cfg, _ := ParseConfig([]Layer{{Source: "s.json", Hooks: map[string][]json.RawMessage{
		"Stop": rawGroups(t, `{"matcher":"WillNeverMatch","hooks":[{"command":"a.sh"}]}`),
	}}})
	if len(cfg.select_(Stop, "")) != 1 {
		t.Error("Stop is matcher-less; its groups must always run")
	}
}

func TestParseConfigWarnsOnUnsupportedFields(t *testing.T) {
	layer := Layer{Source: "s.json", UserLevel: true, Hooks: map[string][]json.RawMessage{
		"PreToolUse": rawGroups(t,
			`{"matcher":"Bash","hooks":[{"command":"x.sh","if":"Bash(rm *)","statusMessage":"..."}]}`),
	}}
	cfg, warns := ParseConfig([]Layer{layer})
	var fields []string
	for _, w := range warns {
		fields = append(fields, w.Message)
	}
	joined := strings.Join(fields, "\n")
	if !strings.Contains(joined, `"if"`) || !strings.Contains(joined, `"statusMessage"`) {
		t.Fatalf("want warnings for unsupported fields, got %v", warns)
	}
	if len(cfg.select_(PreToolUse, "Bash")) != 1 {
		t.Error("the hook itself must still run")
	}
}
