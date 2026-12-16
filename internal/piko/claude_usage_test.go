package piko

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/foundation/problem"
	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/internal/claudeusage"
	"github.com/parallelworks/piko/problems"
	"github.com/parallelworks/piko/serverapi"
	"github.com/stretchr/testify/require"
)

const claudeUsageFixture = `{"rate_limits_available":true,"rate_limits":{"limits":[{"kind":"session","percent":0,"resets_at":"2099-10-29T02:00:00Z"},{"kind":"weekly_all","percent":99,"resets_at":"2099-10-30T17:00:00Z"},{"kind":"weekly_scoped","percent":12,"scope":{"model":{"display_name":"Fable"}}}],"five_hour":{"utilization":50},"spend":{"enabled":true,"percent":25}}}`

func TestClaudeUsageCommand(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_USAGE_JSON", claudeUsageFixture)
	var staleClock atomic.Bool
	release := make(chan struct{})
	rig.server.claudeUsage.cache = claudeusage.New(rig.server.ctx, func(ctx context.Context, name string) claudeusage.Read {
		if staleClock.Load() {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return readClaudeAccountUsage(ctx, rig.server.claudeUsagePolicy.allow, name)
	}, formatClaudeAccountUsage, func() time.Time {
		if staleClock.Load() {
			return time.Now().Add(claudeusage.FreshFor)
		}
		return time.Now()
	})
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(ls.agent.PaletteCommands(), func(c serverapi.SlashCommand) bool { return c.Name == "usage" }) {
		t.Fatal("Claude palette has no /usage command")
	}
	answer, err := newDaemonConn(rig.dial).command(t.Context(), ls.id, "usage", "")
	if err != nil || answer.Note != "" {
		t.Fatalf("answer = %+v, %v", answer, err)
	}
	output := answer.Output
	for _, want := range []string{"Provider usage", "5-hour limit", "0.0% used", "Weekly limit", "99.0% used", "Weekly scoped limit (Fable)", "12.0% used", "Extra usage", "25.0% used", "Resets"} {
		if !strings.Contains(output, want) {
			t.Errorf("usage output missing %q: %s", want, output)
		}
	}
	if strings.Count(output, "5-hour limit") != 1 || strings.Contains(output, "50.0% used") {
		t.Fatalf("legacy windows duplicated structured limits: %s", output)
	}
	if answer.Usage == nil || answer.Usage.FetchedAt == nil {
		t.Fatalf("the answer carries no usage as data, or not when it was read: %+v", answer.Usage)
	}
	answer.Usage.FetchedAt = nil
	require.Equal(t, &serverapi.ProviderUsage{Account: "default", Limits: []serverapi.UsageLimit{
		{ID: "claude_session_0", WindowMinutes: 300, UsedPercent: new(0.0), ResetsAt: new(time.Date(2099, 10, 29, 2, 0, 0, 0, time.UTC))},
		{ID: "claude_weekly_all_1", WindowMinutes: 10080, UsedPercent: new(99.0), ResetsAt: new(time.Date(2099, 10, 30, 17, 0, 0, 0, time.UTC))},
		{ID: "claude_weekly_scoped_2", Kind: "weekly_scoped", WindowMinutes: 10080, Model: "Fable", UsedPercent: new(12.0)},
		{ID: "extra_usage", Kind: "extra_usage", UsedPercent: new(25.0)},
	}}, answer.Usage, "usage as data is the limits the output prints")
	if headerCopy(ls.agent).ClaudeSessionID != "" {
		t.Fatal("usage query started a conversation")
	}
	staleClock.Store(true)
	stale, err := newDaemonConn(rig.dial).command(t.Context(), ls.id, "usage", "")
	staleClock.Store(false)
	close(release)
	if err != nil || !stale.Refreshing || !stale.Cached {
		t.Fatalf("a stale answer should say it comes from the cache the daemon is reading again: %+v %v", stale, err)
	}
	if read, err := newDaemonConn(rig.dial).command(t.Context(), ls.id, "usage", "refresh"); err != nil || read.Refreshing {
		t.Fatalf("a forced read should answer once the read in flight lands: %+v %v", read, err)
	}
	t.Setenv("PW_CLAUDE_USAGE_JSON", `{"rate_limits_available":true,"rate_limits":null}`)
	if kept, err := newDaemonConn(rig.dial).command(t.Context(), ls.id, "usage", "refresh"); err != nil || !strings.Contains(kept.Output, "99.0% used") || kept.Note != "" {
		t.Fatalf("an answer with no limits replaced the last ones: %+v %v", kept, err)
	}
	rig.server.claudeUsage.cache.Forget("default")
	if none, err := newDaemonConn(rig.dial).command(t.Context(), ls.id, "usage", ""); err != nil || none.Note != serverapi.ClaudeUsageLimitsUnavailable || strings.Contains(none.Output, none.Note) || none.Usage == nil || len(none.Usage.Limits) != 0 {
		t.Fatalf("with no limits known the route should carry the note apart from the output, and no limits: %+v %v", none, err)
	}
	t.Setenv("PW_CLAUDE_USAGE_JSON", `{"rate_limits_available":false,"rate_limits":null}`)
	_, err = newDaemonConn(rig.dial).command(t.Context(), ls.id, "usage", "refresh")
	if err == nil {
		t.Fatal("missing usage was shown as zero")
	}
	if !strings.HasPrefix(err.Error(), "Claude Code could not retrieve subscription limits") {
		t.Fatalf("a usage failure led with a generic header: %v", err)
	}
}

func TestClaudeUsageAnswer(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	var info claudecode.UsageInfo
	if err := json.Unmarshal([]byte(claudeUsageFixture), &info); err != nil {
		t.Fatal(err)
	}
	reset := now.Add(2*24*time.Hour + 3*time.Hour + 10*time.Minute)
	info.RateLimits.Limits[1].ResetsAt = &reset
	// Claude Code's own output can quote a credential, which must stay on the computer.
	outdated := fmt.Errorf("Claude Code get_usage: unknown subtype (token sk-ant-secret): %w", claudecode.ErrUsageUnsupported)
	leaky := errors.New("Claude Code exited without a get_usage response: sk-ant-secret in /Users/someone/.claude/.credentials.json")
	for _, tc := range []struct {
		name    string
		read    claudeusage.Read
		want    []string
		without []string
		note    string
		status  int
		code    problem.Code
		detail  string
		remote  bool
	}{
		{
			name: "fresh",
			read: claudeusage.Read{Account: serverapi.ClaudeAccount{Name: "work", FetchedAt: new(now.Add(-10 * time.Second))}, Info: &info},
			want: []string{"Claude Code account: work\n\nProvider usage", "99.0% used\n  Resets in 2d 3h", "Weekly scoped limit (Fable)"},
		},
		{
			name: "cached",
			read: claudeusage.Read{Account: serverapi.ClaudeAccount{Name: "work", FetchedAt: new(now.Add(-5 * time.Minute)), Refreshing: true}, Info: &info},
			want: []string{"Claude Code account: work · 5m ago (refreshing)\n", "99.0% used"},
		},
		{
			name:    "no limits known",
			read:    claudeusage.Read{Account: serverapi.ClaudeAccount{Name: "work", FetchedAt: new(now)}, NoLimits: true},
			want:    []string{"Claude Code account: work"},
			without: []string{"Provider usage", serverapi.ClaudeUsageLimitsUnavailable},
			note:    serverapi.ClaudeUsageLimitsUnavailable,
		},
		{
			name:   "failure on the computer",
			read:   claudeusage.Read{Account: serverapi.ClaudeAccount{Name: "work"}, Err: outdated},
			status: http.StatusConflict,
			code:   problems.ClaudeUpdateRequired.Code,
			detail: outdated.Error(),
		},
		{
			name:   "failure from the web",
			read:   claudeusage.Read{Account: serverapi.ClaudeAccount{Name: "work"}, Err: outdated},
			remote: true,
			status: http.StatusConflict,
			code:   problems.ClaudeUpdateRequired.Code,
			detail: "this Claude Code version cannot report subscription usage; update Claude Code on this computer",
		},
		{
			name:   "unknown failure from the web",
			read:   claudeusage.Read{Account: serverapi.ClaudeAccount{Name: "work"}, Err: leaky},
			remote: true,
			status: http.StatusBadGateway,
			code:   problems.ClaudeUsageUnavailable.Code,
			detail: "Claude Code could not report this account's usage; try again later",
		},
		{
			name:   "signed out",
			read:   claudeusage.Read{Account: serverapi.ClaudeAccount{Name: "work", SignInRequired: true}, Err: claudecode.ErrSignInRequired},
			remote: true,
			status: http.StatusConflict,
			code:   problems.ClaudeSignInRequired.Code,
			detail: msgClaudeSignInRequired,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, note, err := formatClaudeUsageAnswer(tc.read, now, tc.remote)
			if tc.status != 0 {
				p, ok := errors.AsType[*problem.Problem](err)
				if !ok || p.Status != tc.status || p.Code != tc.code || p.Detail != tc.detail {
					t.Fatalf("err = %#v, want %d %q saying %q", err, tc.status, tc.code, tc.detail)
				}
				if tc.remote {
					body, marshalErr := json.Marshal(p)
					require.NoError(t, marshalErr)
					require.NotContains(t, string(body), "sk-ant")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if note != tc.note {
				t.Errorf("note = %q, want %q", note, tc.note)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q:\n%s", want, out)
				}
			}
			for _, unwanted := range tc.without {
				if strings.Contains(out, unwanted) {
					t.Errorf("has %q:\n%s", unwanted, out)
				}
			}
		})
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
			out, err := formatClaudeUsage(&info, absoluteReset(time.FixedZone("CDT", -5*60*60)))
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
