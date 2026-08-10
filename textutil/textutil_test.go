package textutil

import (
	"bytes"
	"strings"
	"testing"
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
