package tui

import "testing"

func TestAtQuery(t *testing.T) {
	cases := []struct {
		in     string
		want   string
		wantOk bool
	}{
		{"@foo", "foo", true},
		{"hi @foo", "foo", true},
		{"@a @b", "b", true},
		{"@./cache@2/", "./cache@2/", true}, // a "@" inside the token must not defeat detection
		{"@~/Downloads", "~/Downloads", true},
		{"@..", "..", true},
		{"@", "", true},
		{"", "", false},
		{"a@b", "", false},      // "@" mid-word, not whitespace-preceded
		{"@foo bar", "", false}, // trailing content after a space
		{"hello", "", false},
		{"hello /foo", "", false}, // a slash token belongs to the command palette
		{"@/foo", "/foo", true},
	}
	for _, c := range cases {
		got, ok := atQuery(c.in)
		if got != c.want || ok != c.wantOk {
			t.Errorf("atQuery(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.wantOk)
		}
	}
}
