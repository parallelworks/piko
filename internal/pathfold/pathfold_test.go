package pathfold

import "testing"

func TestFold(t *testing.T) {
	const want = "/state/cafe\u0301/strasse"
	for _, path := range []string{"/ſtate/CAFÉ/Straße", "/STATE/Cafe\u0301/STRASSE"} {
		if got := Fold(path); got != want {
			t.Errorf("Fold(%q) = %q, want %q", path, got, want)
		}
	}
}
