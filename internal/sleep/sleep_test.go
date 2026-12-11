package sleep_test

import (
	"context"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/internal/sleep"
	"github.com/stretchr/testify/require"
)

func TestFor(t *testing.T) {
	require.NoError(t, sleep.For(t.Context(), time.Millisecond))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, sleep.For(ctx, time.Hour), context.Canceled, "an ended context ends the wait")
}
