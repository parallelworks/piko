package code

import (
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/ossandbox"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
)

func sandboxDescription(method ossandbox.Method, p ossandbox.Policy) string {
	text := string(method) + ": " + method.Summary()
	switch {
	case p.Network:
		text += "; IP network allowed"
	case method == ossandbox.MethodSeatbelt && p.Localhost:
		text += "; host loopback allowed"
	case method == ossandbox.MethodSeatbelt:
		text += "; IP network blocked"
	case method == ossandbox.MethodBwrap:
		text += "; private loopback only"
	}
	if len(p.Sockets) > 0 {
		text += "; selected Unix sockets allowed"
	}
	return text
}

func (sb *shellSandbox) report(output, outside string) string {
	var note string
	switch {
	case sb != nil && sb.err == nil:
		// Name the pinned selection, not a claim that exec succeeded.
		note = "OS sandbox selected: " + sandboxDescription(sb.method, sb.policy)
	case outside != "":
		note = "This command ran outside the sandbox: " + outside
	default:
		return output
	}
	return withShellNote(output, note)
}

// deniedHint is what a failure that reads like a sandbox refusal is told; "" outside the sandbox.
func (sb *shellSandbox) deniedHint() string {
	if sb == nil {
		return ""
	}
	hint := "pw code's OS sandbox may have refused this command."
	if !sb.fullRequired {
		hint += " If it needs more access, " + leaveSandboxHint + "."
	}
	return hint
}

func withShellNote(output, note string) string {
	// The transcript renderer and BashExitCode both expect the exit status last.
	if before, status, ok := strings.CutLast(output, "\n"+serverapi.ExitCodePrefix); ok && !strings.Contains(status, "\n") {
		return before + "\n(" + note + ")\n" + serverapi.ExitCodePrefix + status
	}
	if strings.HasPrefix(output, serverapi.ExitCodePrefix) && !strings.Contains(output, "\n") {
		return "(" + note + ")\n" + output
	}
	return output + "\n(" + note + ")"
}
