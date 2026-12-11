package code

import (
	"context"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/env"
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

// loaderEnv reports an override the dynamic loader reads, such as LD_PRELOAD: the sandbox's launcher, bubblewrap, starts with the command's environment outside the sandbox, so it would load the code it names there.
func loaderEnv(overrides map[string]string) bool {
	for name := range overrides {
		if strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") {
			return true
		}
	}
	return false
}

// agentShellEnv adds git config to the overrides a command the agent runs gets, through GIT_CONFIG_COUNT, so git that another program runs gets it too. Unless keepPrograms, git includes the switch-off for each repository under workspace other than its own, ahead of the entries the user's environment sets so theirs still win; then safe.bareRepository=explicit, so git refuses a repository it finds in a folder shaped like a bare one, even in a command someone approved. git before 2.38 ignores that one; an unreadable inherited count is left alone.
func agentShellEnv(ctx context.Context, workspace string, overrides map[string]string, keepPrograms bool) map[string]string {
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
		// Each entry needs two environment variables. Let Git reject an impossible count without allocating from it.
		if n > 0 && n > (len(overrides)+len(os.Environ()))/2 {
			return overrides
		}
	}
	var entries [][2]string
	if !keepPrograms && workspace != "" {
		entries = gitSwitchOffEntries(ctx, workspace)
	}
	if inherited, ok := inheritedGitConfig(overrides, n); ok {
		entries = append(entries, inherited...)
	} else {
		// git fails on a count past its entries anyway; theirs keep their places.
		entries = append(make([][2]string, n), entries...)
	}
	entries = append(entries, [2]string{"safe.bareRepository", "explicit"})
	out := make(map[string]string, len(overrides)+2*len(entries)+1)
	maps.Copy(out, overrides)
	out["GIT_CONFIG_COUNT"] = strconv.Itoa(len(entries))
	for i, entry := range entries {
		if entry == ([2]string{}) && i < n {
			continue
		}
		out[fmt.Sprintf("GIT_CONFIG_KEY_%d", i)] = entry[0]
		out[fmt.Sprintf("GIT_CONFIG_VALUE_%d", i)] = entry[1]
	}
	return out
}

// inheritedGitConfig are the n entries the Bash tool's env or piko's own environment hands git; false when one is missing.
func inheritedGitConfig(overrides map[string]string, n int) ([][2]string, bool) {
	names := make([]string, 0, 2*n)
	for i := range n {
		names = append(names, fmt.Sprintf("GIT_CONFIG_KEY_%d", i), fmt.Sprintf("GIT_CONFIG_VALUE_%d", i))
	}
	set := env.Present(names)
	maps.Copy(set, overrides)
	out := make([][2]string, n)
	for i := range n {
		key, hasKey := set[names[2*i]]
		value, hasValue := set[names[2*i+1]]
		if !hasKey || !hasValue {
			return nil, false
		}
		out[i] = [2]string{key, value}
	}
	return out, true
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
