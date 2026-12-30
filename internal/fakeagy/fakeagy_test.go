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

// The read comes from a goroutine of the connection's, so a read that doesn't wait can still come late enough. The race detector reports it either way.
func TestTheFakeReadsNothingUntilItHoldsItsConnection(t *testing.T) {
	f := &fake{}
	held := make(chan bool, 1)
	f.connect(io.Discard, firstRead(func() { held <- f.conn != nil }))
	require.True(t, <-held)
}
