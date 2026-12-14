package piko

import (
	"strings"

	"github.com/parallelworks/piko/ossandbox"
	"github.com/parallelworks/piko/serverapi"
)

func sandboxDescription(method ossandbox.Method, p ossandbox.Policy) string {
	return describeSandboxOn(sandboxOn(method, p))
}

// sandboxOn is what a command running under method and p may reach.
func sandboxOn(method ossandbox.Method, p ossandbox.Policy) serverapi.ShellSandbox {
	s := serverapi.ShellSandbox{State: "on", Method: string(method), Sockets: len(p.Sockets) > 0}
	switch {
	case p.Network:
		s.Network = "all"
	case method == ossandbox.MethodSeatbelt && p.Localhost:
		s.Network = "loopback"
	case method == ossandbox.MethodSeatbelt:
		s.Network = "none"
	case method == ossandbox.MethodBwrap:
		s.Network = "private"
	}
	return s
}

func describeSandboxOn(s serverapi.ShellSandbox) string {
	method := ossandbox.Method(s.Method)
	text := string(method) + ": " + method.Summary()
	if network := map[string]string{
		"all":      "IP network allowed",
		"loopback": "host loopback allowed",
		"none":     "IP network blocked",
		"private":  "private loopback only",
	}[s.Network]; network != "" {
		text += "; " + network
	}
	if s.Sockets {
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
	hint := "piko's OS sandbox may have refused this command."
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
