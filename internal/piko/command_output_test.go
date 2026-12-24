package piko

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeOutput(t *testing.T, w *outputWriter, text string) {
	t.Helper()
	n, err := w.Write([]byte(text))
	require.NoError(t, err)
	require.Equal(t, len(text), n)
}

func TestSavedOutputReadsOnFromAnyOffset(t *testing.T) {
	w := newOutputWriter(t.TempDir())
	saved := savedOutput{dir: w.dir}
	chunk, pos, dropped := saved.readFrom(0)
	require.Empty(t, chunk)
	require.Zero(t, pos)
	require.Zero(t, dropped)

	writeOutput(t, w, "one\n")
	chunk, pos, _ = saved.readFrom(pos)
	require.Equal(t, "one\n", chunk)
	writeOutput(t, w, "two\nthree\n")
	chunk, pos, dropped = saved.readFrom(pos)
	require.Equal(t, "two\nthree\n", chunk)
	require.Equal(t, len("one\ntwo\nthree\n"), pos)
	require.Zero(t, dropped)

	content, written := saved.tail(len("three\n"))
	require.Equal(t, "three\n", content)
	require.Equal(t, pos, written)
}

func TestSavedOutputKeepsTwoSegmentsAndCountsWhatItDropped(t *testing.T) {
	w := newOutputWriter(t.TempDir())
	w.segment = 4
	saved := savedOutput{dir: w.dir}
	for _, text := range []string{"aaaa", "bbbb", "cccc", "dd"} {
		writeOutput(t, w, text)
	}
	entries, err := os.ReadDir(w.dir)
	require.NoError(t, err)
	require.Len(t, entries, 2)

	chunk, pos, dropped := saved.readFrom(2)
	require.Equal(t, "ccccdd", chunk)
	require.Equal(t, 6, dropped)
	require.Equal(t, 14, pos)
}

func TestSavedOutputReturnsNoMoreThanTheMemoryBufferKeeps(t *testing.T) {
	w := newOutputWriter(t.TempDir())
	writeOutput(t, w, "old"+strings.Repeat("x", maxShellBufferBytes))
	chunk, _, dropped := savedOutput{dir: w.dir}.readFrom(0)
	require.Len(t, chunk, maxShellBufferBytes)
	require.Equal(t, len("old"), dropped)
}

func TestOutputWriterOutlivesAFolderItCannotWrite(t *testing.T) {
	w := newOutputWriter(t.TempDir())
	require.NoError(t, os.RemoveAll(w.dir))
	writeOutput(t, w, "lost")
	require.NoError(t, os.MkdirAll(w.dir, 0o700))
	writeOutput(t, w, "kept")
	chunk, _, _ := savedOutput{dir: w.dir}.readFrom(0)
	require.Equal(t, "kept", chunk)
	require.NoError(t, w.Close())
}
