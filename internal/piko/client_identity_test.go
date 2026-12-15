package piko

import (
	"testing"

	"github.com/parallelworks/piko/host"
	"github.com/stretchr/testify/assert"
)

func TestAIRequestHeadersIdentifyPWCode(t *testing.T) {
	headers := aiRequestHeaders("research")

	assert.Equal(t, host.Current().UserAgent(), headers["User-Agent"])
	assert.Equal(t, "research", headers["X-Allocation"])
}

func TestAIRequestHeadersOmitEmptyAllocation(t *testing.T) {
	headers := aiRequestHeaders("")

	_, ok := headers["X-Allocation"]
	assert.False(t, ok)
}
