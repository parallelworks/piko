package settings

import "testing"

func TestAttributionEnabled(t *testing.T) {
	on := true
	off := false
	cases := []struct {
		name string
		val  *bool
		want bool
	}{
		{"unset defaults on", nil, true},
		{"explicitly on", &on, true},
		{"explicitly off", &off, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := CodeSettings{IncludeCoAuthoredBy: tc.val}
			if got := c.AttributionEnabled(); got != tc.want {
				t.Errorf("AttributionEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}
