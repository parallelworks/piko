package permissions

import "testing"

func TestParseMode(t *testing.T) {
	tests := []struct {
		in   string
		want Mode
		ok   bool
	}{
		{"read-only", ModeReadOnly, true},
		{"accept-edits", ModeAcceptEdits, true},
		{"bypass-permissions", ModeBypass, true},
		{"plan", ModePlan, true},
		{"workspace-write", 0, false}, // legacy not accepted by ParseMode
		{"full-access", 0, false},
		{"invalid", 0, false},
		{"", 0, false},
	}
	for _, tt := range tests {
		got, ok := ParseMode(tt.in)
		if ok != tt.ok || (ok && got != tt.want) {
			t.Errorf("ParseMode(%q) = (%v,%v), want (%v,%v)", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestModeString(t *testing.T) {
	cases := map[Mode]string{
		ModeReadOnly:    "read-only",
		ModeAcceptEdits: "accept-edits",
		ModeBypass:      "bypass-permissions",
		ModePlan:        "plan",
		Mode(99):        "unknown",
	}
	for m, want := range cases {
		if got := m.String(); got != want {
			t.Errorf("Mode(%d).String() = %q, want %q", m, got, want)
		}
	}
}

func TestModeCycle(t *testing.T) {
	order := []Mode{ModeReadOnly, ModeAcceptEdits, ModeBypass, ModePlan, ModeReadOnly}
	m := ModeReadOnly
	for i := 1; i < len(order); i++ {
		m = m.Cycle()
		if m != order[i] {
			t.Fatalf("cycle step %d = %v, want %v", i, m, order[i])
		}
	}
}
