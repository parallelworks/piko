package grep

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp/syntax"
	"slices"
	"testing"
)

func TestCompilePreservesRegexError(t *testing.T) {
	_, err := Compile("[", Options{Mode: "content"})
	if _, ok := errors.AsType[*syntax.Error](err); !ok {
		t.Errorf("Compile = %v, want a regex syntax error", err)
	}
}

func TestSearchLimitOnlyStopsContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "one")
	const text = "Needle\nneedle\nneedle\nneedle\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	files := []File{{Path: path, Size: int64(len(text))}}
	search := func(mode string) Result {
		t.Helper()
		m, err := Compile("^needle$", Options{Mode: mode, IgnoreCase: true})
		if err != nil {
			t.Fatal(err)
		}
		got, err := m.Search(t.Context(), files, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// Keep the skipped row, the page and one more row so the caller can report truncation.
	want := []Row{
		{Path: path, Number: 1, Sep: ':', Text: "Needle"},
		{Path: path, Number: 2, Sep: ':', Text: "needle"},
		{Path: path, Number: 3, Sep: ':', Text: "needle"},
	}
	if got := search("content").Rows; !slices.Equal(got, want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
	if got := search("count").Counts; !slices.Equal(got, []Count{{Path: path, N: 4}}) {
		t.Errorf("counts = %v, want 4 matches", got)
	}
}

// A canceled search must not wait for another search's large multiline read.
func TestCancelWaitingForLargeRead(t *testing.T) {
	m, err := Compile("a.b", Options{Mode: "content", Multiline: true})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "large")
	if err := os.WriteFile(path, []byte("a\nb"), 0o600); err != nil {
		t.Fatal(err)
	}
	bigReads <- struct{}{}
	defer func() { <-bigReads }()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := m.search(ctx, File{Path: path, Size: wholeReadMax + 1}, 1); got.count != 0 {
		t.Errorf("canceled file search found %d matches", got.count)
	}
}
