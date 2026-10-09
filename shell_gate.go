package code

import (
	"cmp"
	"encoding/json"

	"github.com/parallelworks/core/cmd/cli/cmd/code/permissions"
)

// shellVerdict is the Bash tool's checks applied to a command run outside a tool call.
type shellVerdict int

const (
	shellAllowed shellVerdict = iota
	// shellBlocked is refused whoever asks: validation or the engine says no.
	shellBlocked
	// shellConfig edits pw code's own configuration.
	shellConfig
	// shellRisky asks a person to confirm what the command itself does.
	shellRisky
	// shellUnapproved asks a person to confirm the Bash call.
	shellUnapproved
	// shellApproved runs only on the approval given; the reason is what it settled.
	shellApproved
)

// checkShellCommand gates a command as the Bash tool does; approved settles its confirmations, never its refusals.
func checkShellCommand(engine *permissions.Engine, command, workspace string, remote bool, ceiling permissions.Mode, approved bool) (shellVerdict, string) {
	mode := engine.Mode()
	if remote {
		mode = permissions.Clamp(mode, ceiling)
	}
	validation := permissions.ValidateBashCommand(command, mode, workspace)
	if validation.Blocked {
		return shellBlocked, validation.Reason
	}
	// A local bypass is the user's own standing yes; a remote origin never has one.
	if remote || mode != permissions.ModeBypass {
		if reason := changesProtectedConfig(validation, command, workspace, workspace); reason != "" {
			return shellConfig, reason
		}
	}
	risky := mode != permissions.ModeBypass && (validation.Risk == permissions.BashRiskDestructive || validation.NeedsConfirm)
	confirm := cmp.Or(validation.ConfirmReason, validation.Reason)
	if risky && !approved {
		return shellRisky, confirm
	}
	var d permissions.Decision
	if remote {
		d = engine.DecideRemote("Bash", bashInput(command), ceiling)
	} else {
		d = engine.Decide("Bash", bashInput(command))
	}
	switch {
	case !d.Allow:
		return shellBlocked, d.Reason
	case d.NeedsConfirm && !approved:
		return shellUnapproved, d.Reason
	case risky:
		return shellApproved, confirm
	case d.NeedsConfirm:
		return shellApproved, d.Reason
	}
	return shellAllowed, ""
}

// bashInput is the Bash tool's arguments for command, as hooks and the engine read them.
func bashInput(command string) json.RawMessage {
	args, _ := json.Marshal(map[string]string{"command": command})
	return args
}
