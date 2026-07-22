package code

import (
	"testing"

	"github.com/parallelworks/core/cmd/cli/build"
	"github.com/stretchr/testify/assert"
)

func TestAIRequestHeadersIdentifyPWCode(t *testing.T) {
	headers := aiRequestHeaders("research")

	assert.Equal(t, "pw-code/"+build.BuildVersion, headers["User-Agent"])
	assert.Equal(t, "research", headers["X-Allocation"])
}

func TestAIRequestHeadersOmitEmptyAllocation(t *testing.T) {
	headers := aiRequestHeaders("")

	_, ok := headers["X-Allocation"]
	assert.False(t, ok)
}
