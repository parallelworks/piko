package code

import (
	"testing"

	parallelworks "github.com/parallelworks/sdk/go/v7"
	"github.com/stretchr/testify/assert"
)

func TestCompactRecentStartKeepsToolCallWithAllResults(t *testing.T) {
	messages := []parallelworks.ChatMessage{
		{Role: "system"},
		{Role: "user"},
		{Role: "assistant"},
		{Role: "user"},
		{Role: "assistant"},
		{Role: "tool"},
		{Role: "tool"},
		{Role: "tool"},
		{Role: "tool"},
		{Role: "tool"},
	}

	assert.Equal(t, 4, compactRecentStart(messages, 1))
}
