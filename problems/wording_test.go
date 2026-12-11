package problems

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Ingress sends this exact text and clients match on it, so it can't change.
func TestUnknownErrorMessageWording(t *testing.T) {
	assert.Equal(t, "Unknown error", UnknownErrorMessage)
}

func TestSaysRequestTooLarge(t *testing.T) {
	for _, message := range []string{
		`{"type":"error","error":{"type":"request_too_large"}}`,
		"413 Request Entity Too Large",
		"the request body is too large",
		"Payload Too Large",
	} {
		assert.True(t, SaysRequestTooLarge(message), message)
	}
	for _, message := range []string{"", "Unknown error", "context window exceeded", "too many requests"} {
		assert.False(t, SaysRequestTooLarge(message), message)
	}
}
