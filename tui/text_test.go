package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestWrapText(t *testing.T) {
	text := "the quick brown fox jumps over the lazy dog"
	wrapped := wrapText(text, 12)
	for ln := range strings.SplitSeq(wrapped, "\n") {
		if w := lipgloss.Width(ln); w > 12 {
			t.Errorf("line exceeds width 12: %q (%d)", ln, w)
		}
		if ln != strings.TrimRight(ln, " ") {
			t.Errorf("line has trailing padding: %q", ln)
		}
	}
	// All words survive the wrap.
	if got, want := strings.Join(strings.Fields(wrapped), " "), text; got != want {
		t.Errorf("wrap lost content: got %q, want %q", got, want)
	}
	// Existing newlines (paragraph breaks) are preserved.
	if !strings.Contains(wrapText("a\n\nb", 10), "\n\n") {
		t.Error("paragraph break not preserved")
	}
}

func TestClampLines(t *testing.T) {
	got := clampLines("a\nb\nc\nd\ne", 3)
	lines := strings.Split(got, "\n")
	if len(lines) != 3 {
		t.Fatalf("clampLines(.,3) should yield 3 lines, got %d: %q", len(lines), got)
	}
	if !strings.Contains(lines[2], "more") {
		t.Errorf("last line should be the overflow note, got %q", lines[2])
	}
	if clampLines("a\nb", 5) != "a\nb" {
		t.Error("clampLines should not alter content that already fits")
	}
}

func TestIndentLines(t *testing.T) {
	if got := indentLines("a\nb", "  "); got != "  a\n  b" {
		t.Errorf("indentLines = %q", got)
	}
}

func TestTruncateLine(t *testing.T) {
	if got := truncateLine("hello", 10); got != "hello" {
		t.Errorf("short string should be unchanged, got %q", got)
	}
	if got := truncateLine("hello world", 5); got != "hell…" {
		t.Errorf("truncateLine = %q, want %q (ellipsis counts toward max)", got, "hell…")
	}
	if got := truncateLine("one\ntwo", 100); got != "one two" {
		t.Errorf("newlines should collapse to spaces, got %q", got)
	}
}

func TestShortenPath(t *testing.T) {
	for _, tc := range []struct {
		path  string
		width int
		want  string
	}{
		{"~/dev/core", 20, "~/dev/core"},
		{"~/dev/climate/datasets/era5-reanalysis", 24, "~/dev/…/era5-reanalysis"},
		{"/Users/you/projects/era5-reanalysis", 22, "/…/era5-reanalysis"},
		{"~/a-long-directory/era5-reanalysis", 17, "…/era5-reanalysis"},
		{"~/dev/era5-reanalysis", 12, "~/dev/era5-…"},
		{"~/データ/プロジェクト/気象", 16, "~/データ/…/気象"},
		{"era5-reanalysis", 8, "era5-re…"},
	} {
		path, want := filepath.FromSlash(tc.path), filepath.FromSlash(tc.want)
		got := shortenPath(path, tc.width)
		if got != want || ansi.StringWidth(got) > tc.width {
			t.Errorf("shortenPath(%q, %d) = %q (%d wide), want %q", path, tc.width, got, ansi.StringWidth(got), want)
		}
	}
}
