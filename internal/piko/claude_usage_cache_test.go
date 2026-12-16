package piko

import (
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
)

// settledClaudeAccounts reads as the TUI does, then waits out the daemon's background refresh and reads again.
func settledClaudeAccounts(t *testing.T, rig *clientTestRig, runner *ClientRunner) ([]serverapi.ClaudeAccount, error) {
	t.Helper()
	if _, err := runner.ClaudeAccounts(t.Context(), false); err != nil {
		return nil, err
	}
	names, err := claudecode.Accounts()
	if err != nil {
		t.Fatal(err)
	}
	rig.server.claudeUsage.cache.Accounts(t.Context(), names, true, false)
	return runner.ClaudeAccounts(t.Context(), false)
}

func weekly(a serverapi.ClaudeAccount) float64 {
	if a.WeeklyUsedPercent == nil {
		return -1
	}
	return *a.WeeklyUsedPercent
}

func TestClaudeAccountsRouteServesCachedUsage(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	t.Setenv("PW_CLAUDE_USAGE_JSON", claudeUsageFixture)
	runner := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "native"}, rig.ws, false)
	defer runner.Close()
	first, err := runner.ClaudeAccounts(t.Context(), false)
	if err != nil || len(first) != 1 || !first[0].Refreshing || first[0].WeeklyUsedPercent != nil {
		t.Fatalf("the first read waited for usage: %+v %v", first, err)
	}
	settled, err := settledClaudeAccounts(t, rig, runner)
	if err != nil || len(settled) != 1 || settled[0].Refreshing || settled[0].FetchedAt == nil || weekly(settled[0]) != 99 {
		t.Fatalf("the background read never reached the route: %+v %v", settled, err)
	}
	t.Setenv("PW_CLAUDE_USAGE_JSON", `{"rate_limits_available":true,"rate_limits":{"limits":[{"kind":"weekly_all","percent":41},{"kind":"session","percent":30,"resets_at":"2000-01-01T00:00:00Z"}]}}`)
	if cached, err := runner.ClaudeAccounts(t.Context(), false); err != nil || weekly(cached[0]) != 99 || cached[0].Refreshing {
		t.Fatalf("a fresh answer was read again: %+v %v", cached, err)
	}
	if refreshing, err := runner.ClaudeAccounts(t.Context(), true); err != nil || weekly(refreshing[0]) != 99 || !refreshing[0].Refreshing {
		t.Fatalf("ctrl+r did not keep the last usage while refreshing: %+v %v", refreshing, err)
	}
	fresh, err := settledClaudeAccounts(t, rig, runner)
	if err != nil || len(fresh) != 1 || weekly(fresh[0]) != 41 {
		t.Fatalf("the forced refresh was lost: %+v %v", fresh, err)
	}
	row := fresh[0]
	_, fiveHour, _ := strings.Cut(row.Usage, "\n5-hour limit\n")
	fiveHourLine, _, _ := strings.Cut(fiveHour, "\n")
	if row.FiveHourUsedPercent == nil || *row.FiveHourUsedPercent != 0 || row.FiveHourResetsAt != nil ||
		!strings.HasSuffix(fiveHourLine, " 0.0% used") || strings.Contains(row.Usage, "Resets") {
		t.Fatalf("the refreshed row showed a limit after its reset: %+v", row)
	}
}
