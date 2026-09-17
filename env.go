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
	env := childEnv()
	merged := env[:0]
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if _, replaced := overrides[name]; !replaced {
			merged = append(merged, entry)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		merged = append(merged, name+"="+overrides[name])
	}
	return merged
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
