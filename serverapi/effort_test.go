package serverapi

import "testing"

func TestParseEffort(t *testing.T) {
	cases := []struct {
		in    string
		want  string
		valid bool
	}{
		{" high ", "high", true},
		{"XHIGH", "xhigh", true},
		{"max", "max", true},
		{"default", "high", true},
		{"", "high", true},
		{"minimal", "low", true},
		{"none", "low", true},
		{"turbo", "", false},
	}
	for _, c := range cases {
		got, ok := ParseEffort(c.in)
		if got != c.want || ok != c.valid {
			t.Errorf("ParseEffort(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.valid)
		}
	}
}

func TestModelEffort(t *testing.T) {
	cases := []struct {
		level     string
		supported []string
		want      string
	}{
		{"xhigh", nil, "xhigh"},
		{"high", []string{"low", "medium", "high"}, "high"},
		{"max", []string{"low", "medium", "high"}, "high"},
		{"xhigh", []string{"none", "minimal", "low", "medium", "high", "max"}, "high"},
		{"low", []string{"high", "max"}, "high"},
		{"high", []string{"none"}, ""},
	}
	for _, tc := range cases {
		if got := ModelEffort(tc.level, tc.supported); got != tc.want {
			t.Errorf("ModelEffort(%q, %v) = %q, want %q", tc.level, tc.supported, got, tc.want)
		}
	}
}

func TestEffortRunsAs(t *testing.T) {
	for _, tc := range []struct {
		level     string
		supported []string
		want      string
	}{
		{"high", nil, ""},
		{"high", []string{"low", "high"}, ""},
		{"max", []string{"low", "high"}, ", which this model runs as high"},
		{"max", []string{"none"}, ", though this model has no effort levels"},
	} {
		if got := EffortRunsAs(tc.level, tc.supported); got != tc.want {
			t.Errorf("EffortRunsAs(%q, %v) = %q, want %q", tc.level, tc.supported, got, tc.want)
		}
	}
}
