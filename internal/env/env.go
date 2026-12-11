// Package env holds piko's environment-variable lookups, so they live in
// one place instead of being read wherever they happen to be needed.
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

func WaylandDisplay() string { return os.Getenv("WAYLAND_DISPLAY") }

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
