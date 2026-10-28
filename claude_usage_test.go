package code

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

const claudeUsageFixture = `{"rate_limits_available":true,"rate_limits":{"limits":[{"kind":"session","percent":0,"resets_at":"2026-10-29T02:00:00Z"},{"kind":"weekly_all","percent":99,"resets_at":"2026-10-30T17:00:00Z"},{"kind":"weekly_scoped","percent":12,"scope":{"model":{"display_name":"Fable"}}}],"five_hour":{"utilization":50},"spend":{"enabled":true,"percent":25}}}`

func TestClaudeUsageCommand(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_USAGE_JSON", claudeUsageFixture)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !ls.agent.ProviderUsageAvailable() || !ls.maybeEmitState().ProviderUsageAvailable {
		t.Fatal("Claude usage was hidden from the client")
	}
	if !slices.ContainsFunc(ls.agent.PaletteCommands(), func(c serverapi.SlashCommand) bool { return c.Name == "usage" }) {
		t.Fatal("Claude palette has no /usage command")
	}
	output, err := newDaemonConn(rig.dial).command(t.Context(), ls.id, "usage", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Provider usage", "5-hour limit", "0.0% used", "Weekly limit", "99.0% used", "Weekly scoped limit (Fable)", "12.0% used", "Extra usage", "25.0% used", "Resets"} {
		if !strings.Contains(output, want) {
			t.Errorf("usage output missing %q: %s", want, output)
		}
	}
	if strings.Count(output, "5-hour limit") != 1 || strings.Contains(output, "50.0% used") {
		t.Fatalf("legacy windows duplicated structured limits: %s", output)
	}
	if headerCopy(ls.agent).ClaudeSessionID != "" {
		t.Fatal("usage query started a conversation")
	}
	t.Setenv("PW_CLAUDE_USAGE_JSON", `{"rate_limits_available":false,"rate_limits":null}`)
	if _, err := newDaemonConn(rig.dial).command(t.Context(), ls.id, "usage", ""); err == nil {
		t.Fatal("missing usage was shown as zero")
	}
}

func TestClaudeUsageCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		want       []string
	}{
		{"legacy", `{"rate_limits":{"five_hour":{"utilization":0,"resets_at":"2026-10-29T02:00:00Z"},"seven_day":{"utilization":75},"seven_day_opus":{"utilization":10},"seven_day_sonnet":null,"model_scoped":[{"display_name":"Fable","utilization":20}],"extra_usage":{"is_enabled":true,"utilization":30}}}`, []string{"0.0% used", "75.0% used", "Weekly limit (Opus)", "10.0% used", "Weekly limit (Fable)", "20.0% used", "Extra usage", "30.0% used", "Oct 28, 2026 at 9:00 PM CDT"}},
		{"unknown", `{"rate_limits":{"limits":[{"kind":"new_window","percent":1,"scope":{"model":{"id":"custom-model"}}}]}}`, []string{"new window (custom-model)", "1.0% used"}},
		{"empty", `{"rate_limits":{}}`, nil},
		{"missing", `{}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var info claudecode.UsageInfo
			if err := json.Unmarshal([]byte(tc.data), &info); err != nil {
				t.Fatal(err)
			}
			out, err := formatClaudeUsage(&info, time.FixedZone("CDT", -5*60*60))
			if tc.want == nil {
				if err == nil {
					t.Fatalf("missing limits rendered as usage: %s", out)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q: %s", want, out)
				}
			}
		})
	}
}
