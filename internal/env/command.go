package env

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
)

// Child is the environment for subprocesses (shell, git, rg), with the
// macOS malloc debug vars (MallocStackLogging, …) removed so the child's
// malloc diagnostics don't pollute captured output or the terminal. A shell
// command can still opt back in by setting the var inline.
func Child() []string {
	return withoutMallocDebug(os.Environ())
}

var commandEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidateOverrides rejects an override whose name isn't a shell variable name or whose value holds a NUL byte.
func ValidateOverrides(overrides map[string]string) error {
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

// SetsLoader reports an override the dynamic loader reads, such as LD_PRELOAD: the sandbox's launcher, bubblewrap, starts with the command's environment outside the sandbox, so it would load the code it names there.
func SetsLoader(overrides map[string]string) bool {
	for name := range overrides {
		if strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") {
			return true
		}
	}
	return false
}

// ChildWith is Child with overrides set, each replacing a variable of the same name.
func ChildWith(overrides map[string]string) []string {
	return Merge(Child(), func(name string) bool {
		_, replaced := overrides[name]
		return replaced
	}, overrides)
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
