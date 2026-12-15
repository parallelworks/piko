package grep

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

// A file read as a stream gets each NUL as a line break too, wherever its reads fall.
func TestNulLinesReadsEachNULAsALineBreak(t *testing.T) {
	r := &nulLines{r: iotest.OneByteReader(strings.NewReader("ab\x00c\x00")), first: -1}
	if got, err := io.ReadAll(r); err != nil || string(got) != "ab\nc\n" || r.first != 2 {
		t.Errorf("read %q, %v; first NUL at %d", got, err, r.first)
	}
}

// A stream's lines are a whole file's, however much longer than its buffer they are.
func TestLinesFromReadsAsLinesOfDoes(t *testing.T) {
	collect := func(lines func(func(int, []byte) bool)) []string {
		var got []string
		for n, line := range lines {
			got = append(got, strconv.Itoa(n)+":"+string(line))
		}
		return got
	}
	for _, text := range []string{"", "\n", "a", "a\n", "short\n" + strings.Repeat("y", 100) + "\n\nlast", strings.Repeat("z", 50) + "\n" + strings.Repeat("w", 40)} {
		want := collect(linesOf([]byte(text)))
		if got := collect(linesFrom(bufio.NewReaderSize(strings.NewReader(text), 16))); !slices.Equal(got, want) {
			t.Errorf("linesFrom(%q) = %q, want %q", text, got, want)
		}
	}
}

// A large file checked in chunks shows what reading it a line at a time shows, context reaching across a chunk with
// no match included.
func TestChunksShowWhatLinesShow(t *testing.T) {
	layouts := map[string]func(n, at int) bool{
		"matches throughout": func(n, _ int) bool { return n%997 == 0 },
		"no match in the middle chunk": func(_, at int) bool {
			return at >= chunkSize-300 && at < chunkSize-50 || at >= 2*chunkSize+100 && at < 2*chunkSize+400
		},
	}
	for name, needle := range layouts {
		var b strings.Builder
		for n := 1; b.Len() < 2*chunkSize+chunkSize/4; n++ {
			word := "filler"
			if needle(n, b.Len()) {
				word = "needle"
			}
			fmt.Fprintf(&b, "%s %d\n", word, n)
		}
		b.WriteString("needle at the end")
		data := []byte(b.String())
		for _, c := range []struct {
			mode   string
			around int
		}{{"content", 0}, {"content", 30}, {"count", 0}, {"files_with_matches", 0}} {
			m, err := Compile("needle", Options{Mode: c.mode, Before: c.around, After: c.around})
			if err != nil {
				t.Fatal(err)
			}
			chunked := &output{m: m, file: File{Path: "f"}, need: 1 << 30, binaryAt: -1}
			chunked.chunks(t.Context(), data)
			lined := &output{m: m, file: File{Path: "f"}, need: 1 << 30, binaryAt: -1}
			lined.lines(t.Context(), linesOf(data), nil)
			got, want := chunked.result(), lined.result()
			if want.count == 0 || got.count != want.count || !slices.Equal(got.rows, want.rows) {
				t.Errorf("%s, %s, context %d: chunked finds %d in %d rows, by line %d in %d", name, c.mode, c.around, got.count, len(got.rows), want.count, len(want.rows))
			}
		}
	}
}
