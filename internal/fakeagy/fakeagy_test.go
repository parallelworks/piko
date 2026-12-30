package fakeagy

import (
	"io"
	"testing"

	"github.com/stretchr/testify/require"
)

// firstRead runs as something is first read from it, and then ends.
type firstRead func()

func (r firstRead) Read([]byte) (int, error) {
	r()
	return 0, io.EOF
}

// Without the wait, the read usually still comes after the field is set, so only the race detector tells.
func TestTheFakeReadsNothingUntilItHoldsItsConnection(t *testing.T) {
	f := &fake{}
	held := make(chan bool, 1)
	f.connect(io.Discard, firstRead(func() { held <- f.conn != nil }))
	require.True(t, <-held)
}
