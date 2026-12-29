package turnstop

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// Calls run at once can each ask, so the clock restarts only with the last answer.
func TestStallHoldsNest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = time.Minute
		ctx, touch, stop := WithStallTimeout(t.Context(), budget)
		defer stop()
		releaseFirst, releaseSecond := HoldStall(ctx), HoldStall(ctx)
		synctest.Sleep(2 * budget)
		touch()
		releaseFirst()
		synctest.Sleep(2 * budget)
		require.NoError(t, ctx.Err())

		releaseSecond()
		synctest.Sleep(budget - time.Second)
		require.NoError(t, ctx.Err())
		synctest.Sleep(2 * time.Second)
		require.ErrorIs(t, context.Cause(ctx), context.DeadlineExceeded)
	})
}
