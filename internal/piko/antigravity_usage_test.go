package piko

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/parallelworks/piko/internal/antigravity"
	"github.com/stretchr/testify/assert"
)

func TestAntigravityUsageIsReadOnceMoreAfterJoiningASignedOutRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		errLater := errors.New("read after the sign-in")
		release := make(chan struct{})
		var reads atomic.Int32
		usage := newAntigravityUsageCache(t.Context(), func(ctx context.Context) error {
			if reads.Add(1) > 1 {
				return errLater
			}
			select {
			case <-release:
				return antigravity.ErrSignInRequired
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		usage.rows.Accounts(t.Context(), []string{"work"}, false, false)
		synctest.Wait()
		go func() {
			assert.ErrorIs(t, usage.rows.Usage(t.Context(), "work", false).Read.err, errLater, "a request took the answer of a read begun before it")
		}()
		synctest.Wait()
		close(release)
		synctest.Wait()
		assert.EqualValues(t, 2, reads.Load())
	})
}
