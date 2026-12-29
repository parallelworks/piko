// Package env holds piko's environment-variable lookups, so they live in
// one place instead of being read wherever they happen to be needed. It also
// builds the environment the programs piko starts get, from its own and the
// overrides a command sets, validates those overrides, and keeps the terminal
// a session is driven from, which its hooks get in place of the daemon's own.
package env

import "os"

// CronDisabled reports whether CLAUDE_CODE_DISABLE_CRON turns off piko's
// session scheduler: the /loop skill, the scheduling tools, and the firing of
// tasks already persisted in a session header.
func CronDisabled() bool { return os.Getenv("CLAUDE_CODE_DISABLE_CRON") == "1" }

func OldPWD() string { return os.Getenv("OLDPWD") }

// DaemonTakeover names the protocol a piko daemon started to take over an
// updated daemon's socket must speak.
const DaemonTakeover = "PW_CODE_DAEMON_TAKEOVER"

// TakeDaemonTakeover reads DaemonTakeover and clears it, so the daemon's
// sessions and their subprocesses don't inherit it.
func TakeDaemonTakeover() (string, bool) {
	value, ok := os.LookupEnv(DaemonTakeover)
	if ok {
		_ = os.Unsetenv(DaemonTakeover)
	}
	return value, ok
}

// DaemonHostKey carries the name a piko daemon handing over gave its
// machine, so its successor goes by the same one.
const DaemonHostKey = "PW_CODE_DAEMON_HOST_KEY"

// TakeDaemonHostKey reads DaemonHostKey and clears it, like TakeDaemonTakeover.
func TakeDaemonHostKey() (string, bool) {
	value, ok := os.LookupEnv(DaemonHostKey)
	if ok {
		_ = os.Unsetenv(DaemonHostKey)
	}
	return value, ok
}

// GitSSHCommand is the ssh command git runs, which a git call that must not prompt leaves alone when the user set it.
func GitSSHCommand() string { return os.Getenv("GIT_SSH_COMMAND") }

// Path is the PATH programs are looked up in.
func Path() string { return os.Getenv("PATH") }

// GitConfigCount is how many GIT_CONFIG_KEY_n entries the environment hands git.
func GitConfigCount() string { return os.Getenv("GIT_CONFIG_COUNT") }

func WaylandDisplay() string     { return os.Getenv("WAYLAND_DISPLAY") }
func Display() string            { return os.Getenv("DISPLAY") }
func DBusSessionAddress() string { return os.Getenv("DBUS_SESSION_BUS_ADDRESS") }
func RuntimeDir() string         { return os.Getenv("XDG_RUNTIME_DIR") }

func PlatformContext() string { return os.Getenv("PW_CONTEXT") }
func PlatformHost() string    { return os.Getenv("PW_PLATFORM_HOST") }
func HasAPIKey() bool         { return os.Getenv("PW_API_KEY") != "" }
func InsecureTLS() bool       { return os.Getenv("PW_INSECURE_TLS") == "1" }

func CredentialsDir() string    { return os.Getenv("PW_CREDENTIALS_DIR") }
func TunnelQUIC() string        { return os.Getenv("PW_TUNNEL_QUIC") }
func PlatformProxyHost() string { return os.Getenv("PW_PLATFORM_PROXY_HOST") }

// A pw code session's sandbox, where the platform writes the session's bucket catalog and gh's hosts file (pw code
// pod credentials) for pw buckets and gh to read.
func BucketCatalog() string   { return os.Getenv("PW_BUCKET_CATALOG") }
func GitHubConfigDir() string { return os.Getenv("GH_CONFIG_DIR") }

func SSHConnection() string { return os.Getenv("SSH_CONNECTION") }
func SSHTTY() string        { return os.Getenv("SSH_TTY") }
func Shell() string         { return os.Getenv("SHELL") }
func Pwtty() string         { return os.Getenv("PWTTY") }

// LCTerminal names the terminal emulator. iTerm2 sets it and, unlike
// TERM_PROGRAM, it rides along over ssh as an LC_* variable. Tmux is set inside
// a tmux session, where terminal escapes need passthrough to reach the emulator.
func LCTerminal() string { return os.Getenv("LC_TERMINAL") }
func Tmux() string       { return os.Getenv("TMUX") }

func Term() string        { return os.Getenv("TERM") }
func TermProgram() string { return os.Getenv("TERM_PROGRAM") }
func Zellij() string      { return os.Getenv("ZELLIJ") }

// Editor is the user's preferred editor command, VISUAL winning over EDITOR as
// every other tool resolves it.
func Editor() string {
	if visual := os.Getenv("VISUAL"); visual != "" {
		return visual
	}
	return os.Getenv("EDITOR")
}

func CodeMouse() string { return os.Getenv("PW_CODE_MOUSE") }

// MCPTimeout is the default connect timeout for MCP servers (Claude spec).
func MCPTimeout() string { return os.Getenv("MCP_TIMEOUT") }

// Lookup reads an arbitrary variable by name, for expanding user-defined ${VAR}
// references (hook headers gated by allowedEnvVars, MCP server configs) where the
// name isn't known upfront. For piko's configuration declare a named accessor above.
func Lookup(name string) (string, bool) { return os.LookupEnv(name) }

func ClaudeHookURL() string   { return os.Getenv("PW_CODE_CLAUDE_HOOK_URL") }
func ClaudeHookToken() string { return os.Getenv("PW_CODE_CLAUDE_HOOK_TOKEN") }

// ClaudeHookTokenFile is the file holding the token instead, in pw's state.
func ClaudeHookTokenFile() string { return os.Getenv("PW_CODE_CLAUDE_HOOK_TOKEN_FILE") }

// Present returns the names that are set, with their values; an empty value still counts as set.
func Present(names []string) map[string]string {
	out := map[string]string{}
	for _, name := range names {
		if v, ok := os.LookupEnv(name); ok {
			out[name] = v
		}
	}
	return out
}
