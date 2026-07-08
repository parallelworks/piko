package code

import (
	"reflect"
	"strings"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/mcpclient"
)

func TestSplitPromptArgs(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"456", []string{"456"}},
		{"  a   b  ", []string{"a", "b"}},
		{`"Bug in login flow" high`, []string{"Bug in login flow", "high"}},
		{`'single quoted arg' x`, []string{"single quoted arg", "x"}},
		{`pre"quoted"post`, []string{"prequotedpost"}},
		{`""`, []string{""}},
	}
	for _, tc := range cases {
		if got := splitPromptArgs(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("splitPromptArgs(%q) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

func TestMapPromptArgs(t *testing.T) {
	declared := []mcpclient.PromptArgument{
		{Name: "title", Required: true},
		{Name: "priority"},
	}

	got, err := mapPromptArgs(declared, []string{"Bug in login flow", "high"})
	if err != nil || got["title"] != "Bug in login flow" || got["priority"] != "high" {
		t.Errorf("positional mapping failed: %v %v", got, err)
	}

	// Overflow folds into the last declared argument.
	got, err = mapPromptArgs(declared, []string{"t", "really", "quite", "high"})
	if err != nil || got["priority"] != "really quite high" {
		t.Errorf("overflow fold failed: %v %v", got, err)
	}

	// Optional argument may be omitted; required may not.
	if got, err = mapPromptArgs(declared, []string{"just a title"}); err != nil || got["priority"] != "" {
		t.Errorf("optional omit failed: %v %v", got, err)
	}
	if _, err = mapPromptArgs(declared, nil); err == nil || !strings.Contains(err.Error(), "<title>") {
		t.Errorf("expected missing-required error, got %v", err)
	}
	// An explicitly passed empty value satisfies a required argument.
	if got, err = mapPromptArgs(declared, []string{""}); err != nil || got["title"] != "" {
		t.Errorf("explicit empty required arg rejected: %v %v", got, err)
	}

	// No declared arguments: values are an error, none is fine.
	if _, err = mapPromptArgs(nil, []string{"x"}); err == nil {
		t.Error("expected takes-no-arguments error")
	}
	if got, err = mapPromptArgs(nil, nil); err != nil || got != nil {
		t.Errorf("no-args prompt: %v %v", got, err)
	}
}
