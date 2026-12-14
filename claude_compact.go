package piko

import (
	"context"
	"fmt"
	"strings"
)

type claudeCompaction struct {
	failed          bool
	overflowRetried bool
	// outage is the outage that failed a compaction a context overflow forced, which the turn waits out or reports.
	outage error
}

func (s *claudeCompaction) beforeInput(ctx context.Context, a *Agent, prepared *preparedTurnPrompt, pending int64, force bool, emit turnEmitter) (bool, error) {
	suspended := prepared.skill && a.skillRuntime.RollbackActivation(prepared.activation.Marker)
	_, compacted := s.maybe(ctx, a, pending, force, emit)
	if suspended {
		activation, err := a.skillRuntime.readmitPending(prepared.activation)
		if err != nil {
			return compacted, err
		}
		prepared.activation = activation
	}
	return compacted, nil
}

func (s *claudeCompaction) maybe(ctx context.Context, a *Agent, pending int64, force bool, emit turnEmitter) (changed, compacted bool) {
	if s.failed || ctx.Err() != nil {
		return false, false
	}
	if !force && !shouldCompactWithPending(a.usage, CompactThreshold(a.compactAt, a.compactionWindow()), pending) {
		return false, false
	}
	before := claudeHistoryDigest(a.snapshotMessages())
	defer func() { changed = before != claudeHistoryDigest(a.snapshotMessages()) }()
	if !force && !a.needsCompaction(pending) {
		return false, false
	}
	s.outage = nil
	reason, compacted, err := a.compactConversation(ctx, "auto", "")
	switch {
	case err != nil:
		// An outage passes, so a compaction it failed is tried again at the next chance rather than off for the turn.
		s.failed = !outageFailure(err)
		if force && !s.failed {
			s.outage = err
			break
		}
		if ctx.Err() == nil {
			next := "use /compact to retry"
			if !s.failed {
				next = "trying again after the next response"
			}
			emit.notice(compactionFailedNotice(err, next))
		}
	case compacted:
		emit.notice(autoCompactNotice)
	case reason != "":
		s.failed = true
		emit.notice("\n*Auto-compaction skipped: " + reason + "*\n")
	}
	return false, compacted
}

func compactionFailedNotice(err error, next string) string {
	return fmt.Sprintf("\n*Auto-compaction failed: %v. Context was not reduced; %s.*\n", err, next)
}

// overflowCompactionFailure says why a turn waits out an outage before sending a request that overflowed again.
func overflowCompactionFailure(err error) string {
	return fmt.Sprintf("The conversation is too long to send, and compacting it failed (%s)", strings.TrimSuffix(err.Error(), "."))
}
