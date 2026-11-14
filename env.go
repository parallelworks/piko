package code

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/core/cmd/cli/internal/env"
)

// childEnv is the environment for subprocesses (shell, git, rg), with the
// macOS malloc debug vars (MallocStackLogging, …) removed so the child's
// malloc diagnostics don't pollute captured output or the terminal. A shell
// command can still opt back in by setting the var inline.
func childEnv() []string {
	return withoutMallocDebug(os.Environ())
}

var commandEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validateCommandEnv(overrides map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		if !commandEnvName.MatchString(name) {
			return fmt.Errorf("invalid env name %q: use letters, digits, and underscores, without a leading digit", name)
		}
		if strings.ContainsRune(overrides[name], '\x00') {
			return fmt.Errorf("invalid env value for %q: NUL bytes are not allowed", name)
		}
	}
	return nil
}

// agentShellEnv adds safe.bareRepository=explicit to the overrides a command the agent runs gets, as the next GIT_CONFIG_COUNT entry so inherited ones stay: git then refuses a repository it finds in a folder shaped like a bare one, so config planted there never runs, even in a command someone approved or in git that another program runs. git before 2.38 ignores it; an unreadable inherited count is left alone.
func agentShellEnv(overrides map[string]string) map[string]string {
	count, ok := overrides["GIT_CONFIG_COUNT"]
	if !ok {
		count = env.GitConfigCount()
	}
	n := 0
	if count != "" {
		var err error
		if n, err = strconv.Atoi(count); err != nil || n < 0 {
			return overrides
		}
	}
	out := make(map[string]string, len(overrides)+3)
	maps.Copy(out, overrides)
	out["GIT_CONFIG_COUNT"] = strconv.Itoa(n + 1)
	out[fmt.Sprintf("GIT_CONFIG_KEY_%d", n)] = "safe.bareRepository"
	out[fmt.Sprintf("GIT_CONFIG_VALUE_%d", n)] = "explicit"
	return out
}

func commandEnv(overrides map[string]string) []string {
	return mergeEnv(childEnv(), func(name string) bool {
		_, replaced := overrides[name]
		return replaced
	}, overrides)
}

// mergeEnv drops base's entries whose name drop matches, then appends set in name order.
func mergeEnv(base []string, drop func(name string) bool, set map[string]string) []string {
	out := make([]string, 0, len(base)+len(set))
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if !drop(name) {
			out = append(out, entry)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(set)) {
		out = append(out, name+"="+set[name])
	}
	return out
}

func withoutMallocDebug(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		// Case-sensitive: matches the macOS malloc knobs, not glibc's MALLOC_*.
		if strings.HasPrefix(kv, "Malloc") {
			continue
		}
		out = append(out, kv)
	}
	return out
}
