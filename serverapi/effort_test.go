package serverapi

import (
	"slices"
	"testing"
)

func TestParseEffort(t *testing.T) {
	cases := []struct {
		in    string
		want  string
		valid bool
	}{
		{"default", "", true},
		{"DEFAULT", "", true},
		{" high ", "high", true},
		{"xhigh", "xhigh", true},
		{"max", "max", true},
		{"minimal", "minimal", true},
		{"none", "none", true},
		{"turbo", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := ParseEffort(c.in)
		if got != c.want || ok != c.valid {
			t.Errorf("ParseEffort(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.valid)
		}
	}
}

func TestEffortChoices(t *testing.T) {
	if got := EffortChoices([]string{"low", "high"}); !slices.Equal(got, []string{"default", "low", "high"}) {
		t.Errorf("choices = %v", got)
	}
}
