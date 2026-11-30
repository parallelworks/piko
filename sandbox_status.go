package code

import (
	"context"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

// /status selects for the caller's origin without building a command policy, which can create cache directories.
func (a *Agent) shellSandboxDefault(ctx context.Context) string {
	remote, ceiling := a.preloadOrigin(ctx)
	origin := shellOrigin{mode: a.engine.TurnModeForOrigin(remote, ceiling), remote: remote, engine: a.engine}
	s := LoadSettings(a.cwd())
	sb, outside := selectShellSandbox(ctx, s, origin, false)
	switch {
	case sb != nil && sb.err != nil:
		return "blocked: " + promptLine(sb.err.Error())
	case outside != "":
		return "unavailable: " + promptLine(outside) + "; commands use normal permission checks without the OS sandbox"
	case sb == nil && origin.mode == permissions.ModeBypass:
		return "off in bypass-permissions mode"
	case sb == nil && s.Sandbox != nil && s.Sandbox.Enabled != nil:
		return "off (sandbox.enabled is false)"
	case sb == nil:
		return "off by default in " + origin.mode.String() + " mode"
	default:
		return sandboxDescription(sb.method, sb.policy)
	}
}
