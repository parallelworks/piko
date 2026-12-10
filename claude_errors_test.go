package code

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/backend"
	"github.com/parallelworks/core/cmd/cli/cmd/code/claudecode"
	"github.com/parallelworks/core/cmd/cli/cmd/code/problems"
	"github.com/parallelworks/foundation/problem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheHostRecognisesClaudeCodeFailuresWithoutKnowingTheirTypes(t *testing.T) {
	resetsAt := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	limited := fmt.Errorf("turn: %w", &claudeUsageLimitError{resetsAt: resetsAt, err: errors.New("weekly limit reached")})
	down := fmt.Errorf("turn: %w", &claudeOutageError{status: 529, err: errors.New("overloaded")})
	signedOut := fmt.Errorf("turn: %w", claudecode.ErrSignInRequired)
	refused := errors.New("invalid request: unknown tool")

	assert.True(t, refusedAtUsageLimit(limited))
	assert.Equal(t, "rate_limit", stopFailureType(limited))
	limit, ok := errors.AsType[backend.UsageLimitError](limited)
	require.True(t, ok)
	assert.Equal(t, resetsAt, limit.UsageLimitResetsAt())

	assert.True(t, outageFailure(down))
	assert.False(t, refusedAtUsageLimit(down))

	require.ErrorIs(t, signedOut, claudecode.ErrSignInRequired)
	assert.True(t, backend.IsSignInRequired(signedOut))
	p, ok := errors.AsType[*problem.Problem](mapSessionErr(signedOut))
	require.True(t, ok)
	assert.Equal(t, problems.ClaudeSignInRequired.Code, p.Code)

	for _, err := range []error{limited, down, refused} {
		assert.False(t, backend.IsSignInRequired(err), err)
	}
	assert.False(t, refusedAtUsageLimit(refused))
	assert.False(t, outageFailure(refused))
}
