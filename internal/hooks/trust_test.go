package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A different fingerprint for the same config asks every user to trust their project hooks again.
func TestProjectFingerprintIsStable(t *testing.T) {
	disable := true
	layers := []Layer{
		{Source: "/home/me/.config/pw/code.json", UserLevel: true, Hooks: map[string][]json.RawMessage{
			"Stop": rawGroups(t, `{"hooks":[{"command":"user.sh"}]}`),
		}},
		{Source: "/ws/.agents/settings.json", DisableAllHooks: &disable, AllowedEnvVars: []string{"TOKEN"}, Hooks: map[string][]json.RawMessage{
			"Stop":       rawGroups(t, `{"hooks":[{"type":"command","command":"make lint && echo <ok>"}]}`),
			"PreToolUse": rawGroups(t, "{\n  \"matcher\": \"Bash\",\n  \"hooks\": [{\"command\": \"guard.sh\", \"timeout\": 5}]\n}", `{"hooks":[{"command":"é.sh"}]}`),
		}},
		{Source: "/ws/.claude/settings.json"},
		{Source: "/ws/.agents/settings.local.json", Hooks: map[string][]json.RawMessage{
			"SessionStart": rawGroups(t, `{"hooks":[{"type":"http","url":"https://example.com/?a=1&b=2"}]}`),
		}},
	}
	const want = "686b323cf296d4fc9e49e01671c4532bd265304b0a134d0108b37bfb35d370fa"
	if got := ProjectFingerprint(layers); got != want {
		t.Errorf("fingerprint = %s, want %s", got, want)
	}
	if got := ProjectFingerprint(layers[:1]); got != "" {
		t.Errorf("fingerprint without project hooks = %q, want none", got)
	}
}

func TestSaveTrustedFingerprintFile(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	for ws, fp := range map[string]string{"/ws/a": "one", "/ws/b": "two"} {
		if err := SaveTrustedFingerprint(ws, fp); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(state, "pw", "code-hooks-trust.json")
	if got, err := TrustPath(); err != nil || got != path {
		t.Errorf("TrustPath() = %q, %v, want %q", got, err, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const want = "{\n  \"workspaces\": {\n    \"/ws/a\": \"one\",\n    \"/ws/b\": \"two\"\n  }\n}"
	if string(data) != want {
		t.Errorf("trust file = %s, want %s", data, want)
	}
	if info, err := os.Stat(path); err != nil {
		t.Error(err)
	} else if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Errorf("trust file mode = %v, want 0600", perm)
	}
	if got := TrustedFingerprint("/ws/a"); got != "one" {
		t.Errorf("trusted fingerprint = %q, want one", got)
	}
}

func TestSaveTrustedFingerprintOverANullFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path, err := TrustPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"workspaces":null}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveTrustedFingerprint("/ws", "one"); err != nil {
		t.Fatal(err)
	}
	if got := TrustedFingerprint("/ws"); got != "one" {
		t.Errorf("trusted fingerprint = %q, want one", got)
	}
}

func TestGateProjectFailsClosed(t *testing.T) {
	user := Layer{Source: "user.json", UserLevel: true, Hooks: map[string][]json.RawMessage{"Stop": rawGroups(t, `{"hooks":[{"command":"user.sh"}]}`)}}
	project := func(group string) []Layer {
		return []Layer{user, {Source: "/ws/.agents/settings.json", Hooks: map[string][]json.RawMessage{"Stop": rawGroups(t, group)}}}
	}
	valid, unmarshalable := project(`{"hooks":[{"command":"project.sh"}]}`), project(`{`)
	if got := ProjectFingerprint(unmarshalable); got != UnmarshalableFingerprint {
		t.Fatalf("fingerprint of invalid JSON = %q, want %q", got, UnmarshalableFingerprint)
	}
	trusted := `{"workspaces":{"/ws":"` + ProjectFingerprint(valid) + `"}}`
	for _, tc := range []struct {
		name, file string
		layers     []Layer
		gated      bool
	}{
		{"trusted", trusted, valid, false},
		{"no file", "", valid, true},
		{"malformed file", trusted[:len(trusted)-1], valid, true},
		{"no workspaces", `{"workspaces":null}`, valid, true},
		{"changed config", `{"workspaces":{"/ws":"` + ProjectFingerprint(project(`{"hooks":[{"command":"other.sh"}]}`)) + `"}}`, valid, true},
		{"unmarshalable config", `{"workspaces":{"/ws":"unmarshalable","/launch":"unmarshalable"}}`, unmarshalable, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			if tc.file != "" {
				path, err := TrustPath()
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			kept, warns := GateProject("/ws", "/launch", tc.layers)
			if !tc.gated {
				if len(kept) != 2 || len(warns) != 0 {
					t.Errorf("trusted hooks are gated: kept %v, warnings %v", kept, warns)
				}
				return
			}
			if len(kept) != 1 || !kept[0].UserLevel {
				t.Errorf("kept %v, want only the user's hooks", kept)
			}
			const want = "/ws/.agents/settings.json: project hooks are disabled until you trust them; run /hooks to review, then /hooks trust"
			if len(warns) != 1 || warns[0].String() != want {
				t.Errorf("warnings = %v, want %q", warns, want)
			}
		})
	}
}
