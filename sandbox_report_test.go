package code

import (
	"errors"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/ossandbox"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func TestSandboxReportingMatchesSelection(t *testing.T) {
	for _, tc := range []struct {
		method    ossandbox.Method
		localhost bool
		want      string
	}{
		{ossandbox.MethodSeatbelt, false, "IP network blocked"},
		{ossandbox.MethodSeatbelt, true, "host loopback allowed"},
		{ossandbox.MethodBwrap, true, "private loopback only"},
		{ossandbox.MethodLandlock, false, "pw state not hidden"},
		{ossandbox.MethodSeccomp, false, "no filesystem protection"},
	} {
		sb := &shellSandbox{method: tc.method, policy: ossandbox.Policy{Localhost: tc.localhost}}
		report := sb.report("sample\nExit code: 3", "")
		body, code, ok := serverapi.BashExitCode(report)
		if !ok || code != 3 || !strings.Contains(body, string(tc.method)+":") || !strings.Contains(body, tc.want) {
			t.Errorf("%s report = %q", tc.method, report)
		}
	}
	var disabled *shellSandbox
	if got := disabled.report("sample", ""); got != "sample" {
		t.Error(got)
	}
	if got := disabled.report("sample", "unavailable"); !strings.Contains(got, "ran outside the sandbox: unavailable") {
		t.Error(got)
	}
	if got := (&shellSandbox{err: errors.New("bad policy")}).report("refused", ""); got != "refused" {
		t.Error(got)
	}
}

func TestSandboxDeniedHintFollowsRequirement(t *testing.T) {
	var outside *shellSandbox
	if got := outside.deniedHint(); got != "" {
		t.Errorf("outside the sandbox: %q", got)
	}
	if got := (&shellSandbox{}).deniedHint(); !strings.Contains(got, "dangerouslyDisableSandbox") {
		t.Errorf("optional sandbox hint doesn't say how to leave: %q", got)
	}
	if got := (&shellSandbox{fullRequired: true}).deniedHint(); got == "" || strings.Contains(got, "dangerouslyDisableSandbox") {
		t.Errorf("required sandbox hint = %q, want one that doesn't offer leaving", got)
	}
}

func TestSandboxEnvironmentDescribesActualMethod(t *testing.T) {
	sb := &shellSandbox{method: ossandbox.MethodSeccomp, policy: ossandbox.Policy{Env: map[string]string{"GOCACHE": "isolated"}}}
	overrides := map[string]string{"PW_SANDBOX": "other", "PW_SANDBOX_NETWORK_DISABLED": "0", "GOCACHE": "ordinary", "EXTRA": "value"}
	env := sb.environ(overrides)
	if env["PW_SANDBOX"] != string(sb.method) || env["PW_SANDBOX_NETWORK_DISABLED"] != "1" || env["GOCACHE"] != "isolated" || env["EXTRA"] != "value" || overrides["GOCACHE"] != "ordinary" {
		t.Errorf("env = %v, overrides = %v", env, overrides)
	}
}
