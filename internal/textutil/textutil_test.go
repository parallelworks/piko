package textutil

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTruncateUTF8(t *testing.T) {
	if got := TruncateUTF8([]byte("hello"), 10); string(got) != "hello" {
		t.Errorf("under-limit input must pass through, got %q", got)
	}
	// Cutting mid-rune drops only the partial rune.
	b := []byte(strings.Repeat("é", 10)) // 2 bytes each
	if got := TruncateUTF8(b, 5); string(got) != "éé" {
		t.Errorf("mid-rune cut should keep 4 bytes, got %q (%d bytes)", got, len(got))
	}
	// An invalid byte early in the data must not wipe everything after it.
	data := append([]byte("ab\xffcd"), bytes.Repeat([]byte("x"), 100)...)
	if got := TruncateUTF8(data, 50); len(got) < 40 {
		t.Errorf("early invalid byte must not truncate to %d bytes", len(got))
	}
}

func TestFormatDuration(t *testing.T) {
	tests := []struct {
		in   time.Duration
		want string
	}{
		{400 * time.Millisecond, "0s"},
		{42 * time.Second, "42s"},
		{179 * time.Second, "2m 59s"},
		{time.Hour + 4*time.Minute + 30*time.Second, "1h 4m"},
	}
	for _, tt := range tests {
		if got := FormatDuration(tt.in); got != tt.want {
			t.Errorf("FormatDuration(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestEllipsize(t *testing.T) {
	for _, tt := range []struct {
		in   string
		max  int
		want string
	}{
		{"hello", 5, "hello"},
		{"hello", 4, "hell…"},
		{"hello", 0, "…"},
		{"", 0, ""},
		// max counts bytes, and a rune the cap would split is dropped whole.
		{"ééé", 6, "ééé"},
		{"ééé", 5, "éé…"},
		{"ééé", 3, "é…"},
		{"é", 1, "…"},
	} {
		if got := Ellipsize(tt.in, tt.max); got != tt.want {
			t.Errorf("Ellipsize(%q, %d) = %q, want %q", tt.in, tt.max, got, tt.want)
		}
	}
}

func TestSanitizeMetadata(t *testing.T) {
	for in, want := range map[string]string{
		"plain text, é and 日本":  "plain text, é and 日本",
		"a\tb\nc\rd":            "a b c d",
		"\x1b[31mred\x1b[0m":    "[31mred[0m",
		"\x1b]0;title\x07x":     "]0;titlex",
		"a\x00b\x7fc":           "abc",
		"a\u0080b\u009fc\u00a0": "abc\u00a0",
		"a\u202ab\u202ec":       "abc",
		"a\u2066b\u2069c":       "abc",
		"a\u200bb\u200fc\ufeff": "abc",
		"":                      "",
	} {
		if got := SanitizeMetadata(in); got != want {
			t.Errorf("SanitizeMetadata(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSanitizeMetadataListChangesItemsInPlace(t *testing.T) {
	items := []string{"a\tb", "\x1b[1mBash", ""}
	want := []string{"a b", "[1mBash", ""}
	got := SanitizeMetadataList(items)
	if !slices.Equal(got, want) {
		t.Errorf("SanitizeMetadataList() = %q, want %q", got, want)
	}
	if !slices.Equal(items, want) {
		t.Errorf("the argument is %q after the call, want %q", items, want)
	}
	if got := SanitizeMetadataList(nil); got != nil {
		t.Errorf("SanitizeMetadataList(nil) = %q, want nil", got)
	}
}
