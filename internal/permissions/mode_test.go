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
		{"auto", ModeAuto, true},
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
		ModeAuto:        "auto",
		Mode(99):        "unknown",
	}
	for m, want := range cases {
		if got := m.String(); got != want {
			t.Errorf("Mode(%d).String() = %q, want %q", m, got, want)
		}
	}
}

func TestModeCycle(t *testing.T) {
	cases := map[bool][]Mode{
		false: {ModeReadOnly, ModeAcceptEdits, ModeAuto, ModePlan, ModeReadOnly},
		true:  {ModeReadOnly, ModeAcceptEdits, ModeAuto, ModeBypass, ModePlan, ModeReadOnly},
	}
	for bypass, order := range cases {
		m := ModeReadOnly
		for i := 1; i < len(order); i++ {
			m = m.Cycle(bypass)
			if m != order[i] {
				t.Fatalf("bypass=%v: cycle step %d = %v, want %v", bypass, i, m, order[i])
			}
		}
	}
	// A session already in bypass without it in the cycle still moves on.
	if got := ModeBypass.Cycle(false); got != ModePlan {
		t.Errorf("ModeBypass.Cycle(false) = %v, want plan", got)
	}
}

func TestClampPlacesAutoBetweenAcceptEditsAndBypass(t *testing.T) {
	if got := Clamp(ModeAuto, ModeAcceptEdits); got != ModeAcceptEdits {
		t.Errorf("Clamp(auto, accept-edits) = %v", got)
	}
	if got := Clamp(ModeBypass, ModeAuto); got != ModeAuto {
		t.Errorf("Clamp(bypass, auto) = %v", got)
	}
}
