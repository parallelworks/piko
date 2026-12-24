package inference

import (
	"testing"

	"github.com/parallelworks/piko/host"
	"github.com/stretchr/testify/assert"
)

func TestAIRequestHeadersIdentifyPWCode(t *testing.T) {
	headers := requestHeaders("research")

	assert.Equal(t, host.Current().UserAgent(), headers["User-Agent"])
	assert.Equal(t, "research", headers["X-Allocation"])
}

func TestAIRequestHeadersOmitEmptyAllocation(t *testing.T) {
	headers := requestHeaders("")

	_, ok := headers["X-Allocation"]
	assert.False(t, ok)
}
