package cronspec

import (
	"testing"
	"time"
)

func TestCronParserSyntaxAndVixieDays(t *testing.T) {
	s, err := Parse("*/15 9-17 1,15 * 1-5")
	if err != nil {
		t.Fatal(err)
	}
	loc := time.FixedZone("local", -7*60*60)
	if !s.matches(time.Date(2026, 8, 15, 9, 15, 0, 0, loc)) {
		t.Fatal("expected DOM match on a Saturday")
	}
	if !s.matches(time.Date(2026, 9, 14, 9, 15, 0, 0, loc)) {
		t.Fatal("expected DOW match under Vixie OR")
	}
	if s.matches(time.Date(2026, 8, 16, 9, 15, 0, 0, loc)) {
		t.Fatal("neither day field matches")
	}
	for _, bad := range []string{"* * * *", "0 24 * * *", "0 0 * JAN *", "0 0 * * ?", "*/0 * * * *"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) succeeded", bad)
		}
	}
}

func TestCronNextSunday(t *testing.T) {
	loc := time.FixedZone("local", -7*60*60)
	sunday := time.Date(2026, 8, 16, 9, 15, 0, 0, loc)
	for _, expr := range []string{"15 9 * * 0", "15 9 * * 7"} {
		s, err := Parse(expr)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := s.Next(sunday), sunday.AddDate(0, 0, 7); got != want {
			t.Errorf("%s: next = %v, want %v", expr, got, want)
		}
	}
}

func TestCronJitterIsStableForSavedTasks(t *testing.T) {
	top := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	// Pin the offsets for an existing ID, not just their bounds, so reopening
	// a session after an upgrade keeps its recurring tasks on the same cadence.
	if got := Jitter("job00001", false, top, time.Time{}); got != -18*time.Second {
		t.Fatalf("one-shot jitter = %s", got)
	}
	if got := Jitter("job00001", false, top.Add(5*time.Minute), time.Time{}); got != 0 {
		t.Fatalf("non-boundary one-shot jitter = %s", got)
	}
	if got := Jitter("job00001", true, top, top.Add(10*time.Minute)); got != 179_475_591_638*time.Nanosecond {
		t.Fatalf("recurring jitter = %s", got)
	}
}
