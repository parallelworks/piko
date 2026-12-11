package testrace

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGORACEKeepsTheCallersOptions(t *testing.T) {
	t.Setenv("GORACE", "halt_on_error=1")
	assert.Equal(t, "halt_on_error=1 atexit_sleep_ms=0", GORACE())
}

func TestGORACEWithNoOptions(t *testing.T) {
	t.Setenv("GORACE", "")
	assert.Equal(t, "atexit_sleep_ms=0", GORACE())
}
