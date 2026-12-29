package env

import (
	"strings"
	"sync"
)

// terminalEnvNames identify the terminal a session is driven from; the daemon's
// own values belong to whichever terminal first launched it. Closed on purpose:
// a client may describe its terminal, never set PATH or LD_PRELOAD for hooks.
var terminalEnvNames = []string{
	"TERM_PROGRAM",
	"TERM_PROGRAM_VERSION",
	"TERM_SESSION_ID",
	"LC_TERMINAL",
	"LC_TERMINAL_VERSION",
	"TERMINAL_EMULATOR",
	"__CFBundleIdentifier",
	"ITERM_SESSION_ID",
	"ITERM_PROFILE",
	"WINDOWID",
	"TMUX",
	"TMUX_PANE",
	"STY",
	"WINDOW",
	"ZELLIJ",
	"ZELLIJ_PANE_ID",
	"ZELLIJ_SESSION_NAME",
	"VTE_VERSION",
	"GNOME_TERMINAL_SCREEN",
	"GNOME_TERMINAL_SERVICE",
	"KONSOLE_DBUS_SERVICE",
	"KONSOLE_DBUS_SESSION",
	"KONSOLE_DBUS_WINDOW",
	"KITTY_PID",
	"KITTY_WINDOW_ID",
	"KITTY_LISTEN_ON",
	"ALACRITTY_SOCKET",
	"ALACRITTY_WINDOW_ID",
	"GHOSTTY_RESOURCES_DIR",
	"WARP_IS_LOCAL_SHELL_SESSION",
	"WEZTERM_PANE",
	"WEZTERM_UNIX_SOCKET",
	"WT_SESSION",
	"CMUX_BUNDLED_CLI_PATH",
	"CMUX_PANEL_ID",
	"CMUX_SOCKET",
	"CMUX_SOCKET_PATH",
	"CMUX_SURFACE_ID",
	"CMUX_WORKSPACE_ID",
	"SSH_CLIENT",
	"SSH_CONNECTION",
	"SSH_TTY",
}

var terminalEnvAllowed = func() map[string]bool {
	m := make(map[string]bool, len(terminalEnvNames))
	for _, n := range terminalEnvNames {
		m[n] = true
	}
	return m
}()

const maxTerminalEnvValue = 1024

// TerminalVars are the variables naming the terminal this process runs in: empty, never nil, when none do.
func TerminalVars() map[string]string {
	return sanitizeTerminalEnv(Present(terminalEnvNames))
}

// sanitizeTerminalEnv drops rather than refuses bad entries: terminal context is
// best effort and must never fail a request.
func sanitizeTerminalEnv(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for name, v := range in {
		if !terminalEnvAllowed[name] || len(v) > maxTerminalEnvValue {
			continue
		}
		if strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			continue
		}
		out[name] = v
	}
	return out
}

// Terminal is the terminal a session is driven from, by the variables that name it.
type Terminal struct {
	mu  sync.RWMutex
	env map[string]string
}

// Set keeps the previous context when env is nil, from a client that reports none, and clears it when env is empty.
func (t *Terminal) Set(env map[string]string) {
	if env == nil {
		return
	}
	clean := sanitizeTerminalEnv(env)
	t.mu.Lock()
	t.env = clean
	t.mu.Unlock()
}

// Get is the recorded context; Set replaces the map whole, so it is never mutated.
func (t *Terminal) Get() map[string]string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.env
}

// Apply strips base's terminal vars even with nothing recorded, so hooks never
// see the daemon launcher's terminal.
func (t *Terminal) Apply(base []string) []string {
	return Merge(base, func(name string) bool { return terminalEnvAllowed[name] }, t.Get())
}
