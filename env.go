package code

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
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
