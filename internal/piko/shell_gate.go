package piko

import (
	"cmp"
	"encoding/json"

	"github.com/parallelworks/piko/internal/gitguard"
	"github.com/parallelworks/piko/internal/permissions"
)

// shellVerdict is the Bash tool's checks applied to a command run outside a tool call.
type shellVerdict int

const (
	shellAllowed shellVerdict = iota
	// shellBlocked is refused whoever asks: validation or the engine says no.
	shellBlocked
	// shellConfig edits piko's own configuration.
	shellConfig
	// shellRisky asks a person to confirm what the command itself does.
	shellRisky
	// shellUnapproved asks a person to confirm the Bash call.
	shellUnapproved
	// shellApproved runs only on the approval given; the reason is what it settled.
	shellApproved
)

// checkShellCommand gates a command as the Bash tool does; approved settles its confirmations, never its refusals.
func checkShellCommand(engine *permissions.Engine, command, workspace string, remote bool, ceiling permissions.Mode, approved bool, baseline *repositoryBaseline) (shellVerdict, string) {
	if reason, ok := engine.Denylist().Denies("Bash", bashInput(command)); ok {
		return shellBlocked, reason
	}
	if remote {
		if refusal := opensLocalSession(command); refusal != "" {
			return shellBlocked, refusal
		}
	}
	mode := engine.TurnModeForOrigin(remote, ceiling)
	denied, unchecked := shellDenials(engine, command, nil, workspace, workspace, mode)
	if denied != "" {
		return shellBlocked, denied
	}
	// Bypass doesn't lift it: what the deny rules can't read could be what they refuse.
	if unchecked != "" && !approved {
		return shellRisky, unchecked
	}
	validation := permissions.ValidateBashCommand(command, mode, workspace)
	if validation.Blocked {
		return shellBlocked, validation.Reason
	}
	if remote && changesUserSettings(validation, command, workspace, workspace, nil) {
		return shellConfig, userSettingsReason
	}
	// A local bypass is the user's own standing yes; a remote origin never has one.
	if remote || mode != permissions.ModeBypass {
		if reason := changesProtectedConfig(validation, command, workspace, workspace, nil); reason != "" {
			return shellConfig, reason
		}
		if reason := gitguard.UnprotectedRepository(command, nil, workspace, workspace); reason != "" {
			return shellConfig, reason
		}
		if reason, _ := baseline.check(workspace); reason != "" {
			return shellConfig, reason
		}
	}
	risky := mode != permissions.ModeBypass && (validation.Risk == permissions.BashRiskDestructive || validation.NeedsConfirm)
	confirm := cmp.Or(validation.ConfirmReason, validation.Reason)
	if risky && !approved {
		return shellRisky, confirm
	}
	d := engine.DecideForOrigin("Bash", bashInput(command), remote, ceiling)
	asked := shellAsk(engine, command, nil, workspace, workspace)
	switch {
	case !d.Allow:
		return shellBlocked, d.Reason
	// Allowed-tools can't settle an ask rule, so it reads as the confirmation it needs.
	case asked != "" && !approved:
		return shellRisky, asked
	case d.NeedsConfirm && !approved:
		return shellUnapproved, d.Reason
	case risky:
		return shellApproved, confirm
	case d.NeedsConfirm:
		return shellApproved, d.Reason
	case unchecked != "":
		return shellApproved, unchecked
	case asked != "":
		return shellApproved, asked
	}
	return shellAllowed, ""
}

// bashInput is the Bash tool's arguments for command, as hooks and the engine read them.
func bashInput(command string) json.RawMessage {
	args, _ := json.Marshal(map[string]string{"command": command})
	return args
}
