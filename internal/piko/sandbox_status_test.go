package piko

import (
	"fmt"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/ossandbox"
	"github.com/parallelworks/piko/serverapi"
)

func TestStatusReportsShellSandboxForCaller(t *testing.T) {
	setTestHome(t)
	a := NewAgent(AgentConfig{Model: "me:test/model", Workspace: t.TempDir(), Mode: permissions.ModeAuto})
	t.Cleanup(func() { a.Close(t.Context()) })
	ls := &liveSession{agent: a}
	report := func(remote bool, want string) {
		t.Helper()
		// Status is a read outside a turn: the last turn must not decide whose policy is shown.
		a.engine.SetRemoteTurn(!remote)
		ctx, answer := withCommandAnswer(t.Context())
		output, err := ls.runCommand(ctx, a, "status", "", remote)
		if err != nil || !strings.Contains(answer.ShellSandboxDefault, want) || !strings.Contains(output, serverapi.ShellSandboxStatusLabel+answer.ShellSandboxDefault+"\n") {
			t.Errorf("remote=%t: status %q, field %q, err %v; want %q", remote, output, answer.ShellSandboxDefault, err, want)
		}
		if answer.Status == nil || describeShellSandbox(answer.Status.Sandbox) != answer.ShellSandboxDefault {
			t.Errorf("remote=%t: the sandbox sent as data, %+v, doesn't say %q", remote, answer.Status, answer.ShellSandboxDefault)
		}
	}

	stubSandboxProbe(t, ossandbox.MethodSeatbelt, nil)
	writeUserCode(t, `{"sandbox":{"allowLocalhost":true},"remoteControl":{"maxPermissionMode":"read-only"}}`)
	report(false, "host loopback allowed")
	report(true, "off by default in read-only mode")
	writeUserCode(t, `{"sandbox":{"allowLocalhost":true,"requireFullForWeb":true}}`)
	report(true, "IP network blocked")
	stubSandboxProbe(t, ossandbox.MethodSeccomp, nil)
	report(false, "no filesystem protection")
	report(true, "blocked: full sandbox protection is required")

	stubSandboxProbe(t, "", fmt.Errorf("no usable backend: %w", ossandbox.ErrUnavailable))
	report(false, "unavailable: no usable backend")
	report(true, "blocked: full sandbox protection is required: no usable backend")
	writeUserCode(t, `{"sandbox":{"enabled":false}}`)
	report(false, "off (sandbox.enabled is false)")
	a.engine.TightenSandbox(false, true)
	report(true, "blocked: full sandbox protection is required but sandbox.enabled is false")
}
