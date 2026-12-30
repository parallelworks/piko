package piko

import (
	"context"

	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/parallelworks/piko/serverapi"
)

// /status selects for the caller's origin without building a command policy, which can create cache directories.
func (a *Agent) shellSandboxDefault(ctx context.Context) serverapi.ShellSandbox {
	remote, ceiling := a.preloadOrigin(ctx)
	origin := shellOrigin{mode: a.engine.TurnModeForOrigin(remote, ceiling), remote: remote, engine: a.engine}
	s := config.Load(a.cwd())
	sb, outside := selectShellSandbox(ctx, s, origin, false)
	switch {
	case sb != nil && sb.err != nil:
		return serverapi.ShellSandbox{State: "blocked", Reason: promptLine(sb.err.Error())}
	case outside != "":
		return serverapi.ShellSandbox{State: "unavailable", Reason: promptLine(outside)}
	case sb == nil && origin.mode == permissions.ModeBypass:
		return serverapi.ShellSandbox{State: "off", Off: "bypass"}
	case sb == nil && s.Sandbox != nil && s.Sandbox.Enabled != nil:
		return serverapi.ShellSandbox{State: "off", Off: "disabled"}
	case sb == nil:
		return serverapi.ShellSandbox{State: "off", Off: "mode", Mode: origin.mode.String()}
	default:
		return sandboxOn(sb.method, sb.policy)
	}
}

// describeShellSandbox words a sandbox state for /status.
func describeShellSandbox(s serverapi.ShellSandbox) string {
	switch s.State {
	case "blocked":
		return "blocked: " + s.Reason
	case "unavailable":
		return "unavailable: " + s.Reason + "; commands use normal permission checks without the OS sandbox"
	case "on":
		return describeSandboxOn(s)
	}
	switch s.Off {
	case "bypass":
		return "off in bypass-permissions mode"
	case "disabled":
		return "off (sandbox.enabled is false)"
	default:
		return "off by default in " + s.Mode + " mode"
	}
}

func (a *Agent) pinWorkspaceSandbox() {
	r := config.Load(a.cwd()).WorkspaceSandboxRequirements()
	a.engine.TightenSandbox(r.Required, r.RequireFullForWeb)
}
