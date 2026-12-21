package gitguard

import (
	"maps"
	"os"
	"strconv"
	"testing"
)

func TestShellOverridesAddSafeBareRepository(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "")
	want := map[string]string{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "safe.bareRepository", "GIT_CONFIG_VALUE_0": "explicit"}
	if got := ShellOverrides(t.Context(), "", nil, false); !maps.Equal(got, want) {
		t.Errorf("no inherited count: %v, want %v", got, want)
	}

	t.Setenv("GIT_CONFIG_COUNT", "2")
	if got := ShellOverrides(t.Context(), "", nil, false); got["GIT_CONFIG_COUNT"] != "3" || got["GIT_CONFIG_KEY_2"] != "safe.bareRepository" || got["GIT_CONFIG_VALUE_2"] != "explicit" {
		t.Errorf("an inherited count of 2: %v, want the third entry", got)
	}

	overrides := map[string]string{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "x", "FOO": "bar"}
	got := ShellOverrides(t.Context(), "", overrides, false)
	if got["GIT_CONFIG_COUNT"] != "2" || got["GIT_CONFIG_KEY_1"] != "safe.bareRepository" || got["GIT_CONFIG_KEY_0"] != "user.name" || got["FOO"] != "bar" {
		t.Errorf("the Bash tool's own count: %v, want its entries kept and the second added", got)
	}
	if len(overrides) != 4 {
		t.Errorf("the overrides passed in changed: %v", overrides)
	}

	impossible := map[string]string{"GIT_CONFIG_COUNT": strconv.Itoa(len(os.Environ()) + 1)}
	if got := ShellOverrides(t.Context(), "", impossible, false); !maps.Equal(got, impossible) {
		t.Errorf("a count past the available variables: %v, want it left for Git to reject", got)
	}

	t.Setenv("GIT_CONFIG_COUNT", "bogus")
	if got := ShellOverrides(t.Context(), "", nil, false); got != nil {
		t.Errorf("an unreadable inherited count: %v, want it left alone", got)
	}
}
