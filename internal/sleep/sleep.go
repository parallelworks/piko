// Package sleep waits out a delay that ends early with its context.
package sleep

import (
	"context"
	"time"
)

// For waits d, or until ctx ends, and then answers ctx's error.
func For(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
